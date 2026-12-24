package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/virtmm/svmmctl/internal/client"
)

var repoIDPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// gitopsStatus is STATE/status.json: what the last round did.
type gitopsStatus struct {
	Repo   string   `json:"repo"`
	Branch string   `json:"branch"`
	Path   string   `json:"path"`
	Commit string   `json:"commit"`
	At     string   `json:"at"`
	Exit   int      `json:"exit"`
	Lines  []string `json:"lines"`
}

type puller struct {
	repo, repoID, branch, path, state string
	c                                 *client.Client
	ctx                               context.Context // ends the git commands of a round; c has it too
	stdout, stderr                    io.Writer
}

// defaultStateDir is $XDG_STATE_HOME/svmmctl/gitops, or ~/.local/state/svmmctl/gitops.
func defaultStateDir(getenv func(string) string) string {
	base := getenv("XDG_STATE_HOME")
	if base == "" {
		home := getenv("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "svmmctl", "gitops")
}

func gitopsCmd(args []string, stdout, stderr io.Writer, getenv func(string) string, output string) int {
	if len(args) == 0 {
		return usageError(stderr, "gitops needs pull or status")
	}
	switch args[0] {
	case "status":
		state := defaultStateDir(getenv)
		extra, err := subFlags("gitops status", args[1:], func(fs *flag.FlagSet) { fs.StringVar(&state, "state", state, "") })
		if err == nil && len(extra) > 0 {
			err = errors.New("gitops status takes only flags")
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		return gitopsShowStatus(stdout, stderr, state, output)
	case "pull":
		p := puller{stdout: stdout, stderr: stderr}
		var interval time.Duration
		var once bool
		extra, err := subFlags("gitops pull", args[1:], func(fs *flag.FlagSet) {
			fs.StringVar(&p.repo, "repo", "", "")
			fs.StringVar(&p.repoID, "repo-id", "", "")
			fs.StringVar(&p.branch, "branch", "main", "")
			fs.StringVar(&p.path, "path", ".", "")
			fs.StringVar(&p.state, "state", defaultStateDir(getenv), "")
			fs.DurationVar(&interval, "interval", time.Minute, "")
			fs.BoolVar(&once, "once", false, "")
		})
		if err == nil {
			err = checkPullArgs(extra, p.repo, p.repoID, p.branch, p.path, interval)
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		if p.c, err = newClient(getenv); err != nil {
			fmt.Fprintln(stderr, "svmmctl:", err)
			return exitConfig
		}
		warnTokenFile(stderr, getenv)
		return p.run(interval, once)
	default:
		return usageError(stderr, fmt.Sprintf("gitops: unknown command %q, use pull or status", args[0]))
	}
}

func checkPullArgs(extra []string, repo, repoID, branch, path string, interval time.Duration) error {
	switch {
	case len(extra) > 0:
		return errors.New("gitops pull takes only flags")
	case repo == "":
		return errors.New("gitops pull needs -repo URL")
	case strings.HasPrefix(repo, "-"):
		return fmt.Errorf("-repo %q must not start with -", repo)
	case !repoIDPattern.MatchString(repoID):
		return fmt.Errorf("gitops pull needs -repo-id NAME, matching [a-z0-9-]+, not %q", repoID)
	case branch == "" || strings.HasPrefix(branch, "-"):
		return fmt.Errorf("-branch %q must not be empty or start with -", branch)
	case filepath.IsAbs(path) || !filepath.IsLocal(filepath.Clean(path)):
		return fmt.Errorf("-path %q must be a relative path inside the repository", path)
	case interval <= 0:
		return errors.New("-interval must be more than zero")
	}
	if err := exec.Command("git", "check-ref-format", "--branch", branch).Run(); err != nil {
		return fmt.Errorf("-branch %q is not a valid branch name", branch)
	}
	return nil
}

// run holds the lock on STATE and pulls once, or every interval until SIGINT or SIGTERM,
// which also end a round in flight.
func (p *puller) run(interval time.Duration, once bool) int {
	if err := os.MkdirAll(p.state, 0o700); err != nil {
		fmt.Fprintln(p.stderr, "svmmctl:", err)
		return 1
	}
	lock, err := os.OpenFile(filepath.Join(p.state, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(p.stderr, "svmmctl:", err)
		return 1
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintf(p.stderr, "svmmctl: another puller runs on the state directory %s: %v\n", p.state, err)
		return exitRefused
	}
	p.ctx = context.Background()
	if once {
		return p.round()
	}
	ctx, stop := signal.NotifyContext(p.ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	p.ctx, p.c = ctx, p.c.WithContext(ctx)
	for {
		if code := p.round(); code != 0 && ctx.Err() == nil {
			fmt.Fprintf(p.stderr, "svmmctl: gitops round failed with exit %d, next in %s\n", code, interval)
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(interval):
		}
	}
}

// lineWriter collects the lines written to it, in order, and passes them on.
type lineWriter struct {
	mu    *sync.Mutex
	buf   *bytes.Buffer
	out   io.Writer
	lines *[]string
}

func (w lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(b)
	for {
		i := bytes.IndexByte(w.buf.Bytes(), '\n')
		if i < 0 {
			break
		}
		*w.lines = append(*w.lines, string(w.buf.Next(i + 1)[:i]))
	}
	return w.out.Write(b)
}

// round fetches the branch, applies -path with pruning and records the result in status.json.
func (p *puller) round() int {
	st := gitopsStatus{Repo: redactRepo(p.repo), Branch: p.branch, Path: p.path, Lines: []string{}}
	var mu sync.Mutex
	var bo, be bytes.Buffer
	stdout := lineWriter{&mu, &bo, p.stdout, &st.Lines}
	stderr := lineWriter{&mu, &be, p.stderr, &st.Lines}
	st.Exit = p.apply(stdout, stderr, &st.Commit)
	st.At = time.Now().UTC().Format(time.RFC3339)
	if err := writeStatus(p.state, &st); err != nil {
		fmt.Fprintln(p.stderr, "svmmctl: status.json:", err)
		return worse(st.Exit, exitFailed)
	}
	return st.Exit
}

func (p *puller) apply(stdout, stderr io.Writer, commit *string) int {
	checkout := filepath.Join(p.state, "checkout")
	head, err := p.sync(checkout)
	if err != nil {
		fmt.Fprintln(stderr, "svmmctl:", err)
		return 1
	}
	*commit = head
	dir, err := insideCheckout(checkout, p.path)
	if err != nil {
		fmt.Fprintln(stderr, "svmmctl:", err)
		return exitRefused
	}
	repoID, err := readGitOps(dir)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "svmmctl: gitops.yaml in %s: %v\n", p.path, err)
		return exitRefused
	case repoID == "":
		fmt.Fprintf(stderr, "svmmctl: no gitops.yaml (repo_id: NAME) at the root of %s: refusing to apply\n", p.path)
		return exitRefused
	case repoID != p.repoID:
		// The repository must not choose whose workloads a prune deletes.
		fmt.Fprintf(stderr, "svmmctl: gitops.yaml in %s says repo_id %q, but this puller is -repo-id %q: refusing to apply\n", p.path, repoID, p.repoID)
		return exitRefused
	}
	src, err := loadWorkloads(dir)
	if err != nil {
		fmt.Fprintln(stderr, "svmmctl:", err)
		return exitRefused
	}
	opts := reconcileOpts{manager: "gitops:" + p.repoID, prune: true, orphans: true}
	err = reconcile(p.c, stdout, stderr, false, src.Files, opts)
	var exit *exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		if exit.msg != "" {
			fmt.Fprintln(stderr, "svmmctl:", exit.msg)
		}
		return exit.code
	default:
		fmt.Fprintln(stderr, "svmmctl:", err)
		return 1
	}
}

// insideCheckout resolves -path in the checkout and refuses one that leaves it through a symlink.
func insideCheckout(checkout, path string) (string, error) {
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(checkout, path))
	if err != nil {
		return "", fmt.Errorf("-path %s: %v", path, errors.Unwrap(err))
	}
	if rel, err := filepath.Rel(root, dir); err != nil || !filepath.IsLocal(rel) && rel != "." {
		return "", fmt.Errorf("-path %s leaves the repository", path)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("-path %s is not a directory in the repository", path)
	}
	return dir, nil
}

// isDir says whether p is a directory itself, not a symlink to one.
func isDir(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.IsDir()
}

// sync clones the branch into checkout the first time, then fetches it and makes the checkout
// hold that commit and nothing else. It returns the full hash of the commit checked out.
func (p *puller) sync(checkout string) (string, error) {
	// A symlink is not a clone this puller made: RemoveAll drops the link, not its target.
	if !isDir(checkout) || !isDir(filepath.Join(checkout, ".git")) {
		if err := os.RemoveAll(checkout); err != nil {
			return "", err
		}
		if _, err := p.git("", "clone", "-q", "--branch", p.branch, "--single-branch", "--", p.repo, checkout); err != nil {
			return "", err
		}
	} else {
		if _, err := p.git(checkout, "remote", "set-url", "origin", p.repo); err != nil {
			return "", err
		}
		if _, err := p.git(checkout, "fetch", "-q", "origin", p.branch); err != nil {
			return "", err
		}
		if _, err := p.git(checkout, "reset", "-q", "--hard", "FETCH_HEAD"); err != nil {
			return "", err
		}
		// reset leaves untracked and ignored files, and a workload file among them would be applied.
		if _, err := p.git(checkout, "clean", "-q", "-ffdx"); err != nil {
			return "", err
		}
	}
	return p.git(checkout, "rev-parse", "--verify", "HEAD^{commit}")
}

// gitTimeout ends a git command that hangs, so a stalled fetch cannot hold the lock forever.
var gitTimeout = 10 * time.Minute

// gitAllowProtocol is what git may talk to: no file:, ext:: or git:// remote, so a -repo that
// comes from a config cannot make git run a helper or read a local path. Tests that use local
// remotes override it.
var gitAllowProtocol = "https:ssh"

// git runs git without a shell or a prompt; its messages never show the repo's credentials.
// With a dir, git works on the repository in dir and on no other.
func (p *puller) git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(p.ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	// SIGTERM lets a clone remove its half-made checkout; WaitDelay kills a git that stays.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = dir
	// A transfer slower than 1 KB/s for a minute is dropped; the timeout covers the rest.
	// An inherited GIT_DIR or GIT_WORK_TREE would point reset and clean at another repository, and
	// so would git's search in the parents when dir/.git is broken.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == "GIT_DIR" || k == "GIT_WORK_TREE" || k == "GIT_INDEX_FILE"
	})
	if dir != "" {
		cmd.Env = append(cmd.Env, "GIT_DIR=.git", "GIT_WORK_TREE=.")
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true", "GIT_ALLOW_PROTOCOL="+gitAllowProtocol,
		"GIT_HTTP_LOW_SPEED_LIMIT=1000", "GIT_HTTP_LOW_SPEED_TIME=60")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(strings.ReplaceAll(errb.String(), p.repo, redactRepo(p.repo)))
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// redactRepo drops the user, password, query and fragment of a URL: a token in -repo never
// reaches output or status.json.
func redactRepo(repo string) string {
	u, err := url.Parse(repo)
	if err != nil && strings.Contains(repo, "://") {
		return "(a URL that does not parse)" // it may hold a password anywhere
	}
	if err != nil || (u.User == nil && u.RawQuery == "" && u.Fragment == "") {
		return repo
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

func writeStatus(state string, st *gitopsStatus) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(state, ".status-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(state, "status.json"))
}

func gitopsShowStatus(stdout, stderr io.Writer, state, output string) int {
	b, err := os.ReadFile(filepath.Join(state, "status.json"))
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "svmmctl: no gitops round has run on %s yet\n", state)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "svmmctl:", err)
		return 1
	}
	if output == "json" {
		if err := emit(stdout, b); err != nil {
			fmt.Fprintln(stderr, "svmmctl: writing output:", err)
			return 1
		}
		return 0
	}
	var st gitopsStatus
	if err := json.Unmarshal(b, &st); err != nil {
		fmt.Fprintf(stderr, "svmmctl: %s: %v\n", filepath.Join(state, "status.json"), err)
		return 1
	}
	short := st.Commit
	if len(short) > 7 {
		short = short[:7]
	}
	o := &outWriter{w: stdout}
	tw := tabwriter.NewWriter(o, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tBRANCH\tCOMMIT\tAT\tEXIT")
	fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\n", redactRepo(st.Repo), st.Branch, dash(short), st.At, st.Exit)
	tw.Flush()
	for _, l := range st.Lines {
		fmt.Fprintln(o, l)
	}
	if o.err != nil {
		fmt.Fprintln(stderr, "svmmctl: writing output:", o.err)
		return 1
	}
	return 0
}
