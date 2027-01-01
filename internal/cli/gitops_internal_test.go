package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultStateDir(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if got := defaultStateDir(env(map[string]string{"XDG_STATE_HOME": "/x", "HOME": "/h"})); got != filepath.FromSlash("/x/svmmctl/gitops") {
		t.Fatalf("with XDG_STATE_HOME: %s", got)
	}
	if got := defaultStateDir(env(map[string]string{"HOME": "/h"})); got != filepath.FromSlash("/h/.local/state/svmmctl/gitops") {
		t.Fatalf("without: %s", got)
	}
}

func TestRedactRepoDropsEveryCredentialPlace(t *testing.T) {
	for in, want := range map[string]string{
		"https://u:tok@git.example.com/x.git":             "https://git.example.com/x.git",
		"https://git.example.com/x.git?private_token=tok": "https://git.example.com/x.git",
		"https://git.example.com/x.git#tok":               "https://git.example.com/x.git",
		"https://git.example.com/x.git":                   "https://git.example.com/x.git",
		"/srv/git/x.git":                                  "/srv/git/x.git",
		"git@git.example.com:infra/x.git":                 "git@git.example.com:infra/x.git",
		"https://u:tok@git.example.com/x%zz.git":          "(a URL that does not parse)",
	} {
		if got := redactRepo(in); got != want {
			t.Errorf("redactRepo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAHungGitIsEnded(t *testing.T) {
	old := gitTimeout
	gitTimeout = 200 * time.Millisecond
	defer func() { gitTimeout = old }()
	start := time.Now()
	// `git -c alias.hang='!sleep 30' hang` stands in for a stalled fetch.
	if _, err := (&puller{ctx: context.Background()}).git(t.TempDir(), "-c", "alias.hang=!sleep 30", "hang"); err == nil {
		t.Fatal("a hung git must fail")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

// The context of the puller, which a signal ends, ends a git that hangs long before gitTimeout.
func TestGitEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (&puller{ctx: ctx}).git(t.TempDir(), "-c", "alias.hang=!sleep 30", "hang"); err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v after %s", err, time.Since(start))
	}
}

// By default git may only use https and ssh: a file: remote is refused.
func TestGitRefusesFileRemotesByDefault(t *testing.T) {
	remote := filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	old := gitAllowProtocol
	defer func() { gitAllowProtocol = old }()
	gitAllowProtocol = "https:ssh"
	if _, err := (&puller{ctx: context.Background()}).git("", "clone", "-q", remote, filepath.Join(t.TempDir(), "c")); err == nil {
		t.Fatal("git cloned a file: remote")
	}
}

// git drops the user part from the URLs it prints, so each secret must go on its own too.
func TestGitOutputHidesEverySecretOfTheURL(t *testing.T) {
	say := func(repo, msg string) string {
		_, err := (&puller{ctx: context.Background(), repo: repo}).git("", "-c", fmt.Sprintf("alias.say=!echo \"%s\" >&2; exit 1", msg), "say")
		if err == nil {
			t.Fatal("say must fail")
		}
		return err.Error()
	}
	got := say("https://usertok:p%40sstok@h.example/x.git?private_token=qu%2Btok&ref=other#fragtok",
		"cannot access https://h.example/x.git?private_token=qu%2Btok/ and qu+tok, other, #fragtok, usertok, p%40sstok, p@sstok")
	for _, secret := range []string{"qu%2Btok", "qu+tok", "other", "fragtok", "usertok", "sstok"} {
		if strings.Contains(got, secret) {
			t.Errorf("%s is in %q", secret, got)
		}
	}
	if !strings.Contains(got, "cannot access https://h.example/x.git") {
		t.Errorf("the message is lost: %q", got)
	}
	if got := say("https://u:p@h.example/x%zz.git?t=tok", "https://h.example/x%zz.git?t=tok/"); strings.Contains(got, "tok") {
		t.Errorf("a URL that does not parse: %q", got)
	}
	if got := say("ssh://git@h.example/x.git", "git@h.example: Permission denied"); !strings.Contains(got, "git@h.example: Permission") {
		t.Errorf("an ssh user is no secret: %q", got)
	}
}

// A disk that ignores case opens the directory vms as VMS: the checks would match nothing.
func TestCheckTreeRefusesAPathInAnotherCase(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "vms"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vms", "web.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &puller{ctx: context.Background()}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-q", "-m", "one"},
	} {
		if _, err := p.git(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	for dir, ok := range map[string]bool{".": true, "vms": true, "VMS": false} {
		if err := p.checkTree(root, filepath.Join(root, dir)); (err == nil) != ok {
			t.Errorf("%s: %v", dir, err)
		}
	}
}
