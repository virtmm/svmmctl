// Package cli parses the command line of svmmctl and prints the answers.
package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/virtmm/svmmctl/internal/client"
)

const usage = `usage: svmmctl [-o table|json] COMMAND

commands:
  whoami                      who the token is, its role and clusters
  clusters                    the clusters you can see
  hosts                       the hosts you can see
  vms [-q TEXT] [-cluster ID] [-host UUID] [-state STATE]
                              the VMs you can see; -q matches name, UUID, IP or MAC
  vm show VM                  one VM in JSON
  vm ACTION [-wait DUR] VM    ACTION is start, stop, force_stop, reboot, pause or resume;
                              -wait waits up to DUR (e.g. 2m) for the result
  command [-wait DUR] ID      a command's status; -wait waits while it is pending
  user password NAME          a new password for a user, one line on stdin (administrator token)
  api METHOD PATH [-d -]      any API call; -d - reads a JSON body from stdin

  get workloads               the workloads you can see
  get workload ID             one workload in JSON
  diff [-manager NAME] -f PATH
                              what apply would change; exit 4 when it would change something
  apply [-prune] [-force] [-manager NAME] -f PATH
                              make the workloads of NAME (default svmmctl) match the files;
                              -prune deletes NAME's workloads that have no file and needs
                              an explicit -manager, one per directory
                              (only with a directory; a single file has no orphans;
                              a directory without any file is refused, exit 5),
                              -force takes over workloads of another manager
  delete [-force] [-manager NAME] -f FILE | delete [-force] [-manager NAME] workload ID
                              delete the file's workload, or the given one, when NAME
                              (default svmmctl) manages it; -force deletes another
                              manager's; a file in a gitops repository is refused

  gitops pull -repo URL -repo-id NAME [-branch B] [-path DIR] [-state DIR] [-interval D] [-once]
                              keep the branch (default main) applied as manager gitops:REPO_ID,
                              with pruning; DIR (default the repo root) holds gitops.yaml;
                              a round every D (default 1m), or one with -once;
                              one puller per state directory (default
                              $XDG_STATE_HOME/svmmctl/gitops)
  gitops status [-state DIR]  the last round; needs no server and no token

With -o json, diff, apply and delete print one object: {"results":[{"id","name","action","reason"}],"exit":N}.

PATH is a workload file (.yaml or .yml, one workload each) or a directory of them, walked
recursively. Under a directory with a gitops.yaml (repo_id: NAME), found in PATH's directory or a
parent up to the one that holds .git, the manager is gitops:NAME, and
apply refuses: use diff there, or let svmmctl gitops pull apply it.

VM is the VM's name (it must match one VM exactly) or AGENT_ID/UUID.
Flags go before the positional arguments.

environment:
  SVMM_SERVER      https://host:port of the SVMM server
  SVMM_TOKEN       API token (or SVMM_TOKEN_FILE, a file that holds it; a warning if group or
                   other can read it)
  SVMM_CA          PEM file of the CA that signed the server certificate

exit status: 0 ok, 1 the request failed, 2 bad usage, 3 the configuration cannot work,
4 diff found changes, 5 refused (a bad file, another manager, a gitops repository, or 409, 412, 422)
`

// Exit statuses.
const (
	exitOK      = 0
	exitFailed  = 1 // the server or the network failed, or the command ended badly
	exitUsage   = 2 // bad arguments
	exitConfig  = 3 // SVMM_SERVER, the token or the CA cannot work
	exitChanges = 4 // diff found changes
	exitRefused = 5 // a file, another manager or a gitops repository refused the change
)

// Run is svmmctl: it returns one of the exit statuses above.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("svmmctl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	output := fs.String("o", "table", "output: table or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *output != "table" && *output != "json" {
		fmt.Fprintf(stderr, "svmmctl: -o must be table or json, not %q\n", *output)
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return 2
	}

	var run func(*client.Client) error
	switch rest[0] {
	case "whoami":
		if len(rest) != 1 {
			return usageError(stderr, "whoami takes no arguments")
		}
		run = func(c *client.Client) error { return whoami(c, stdout, *output) }
	case "clusters", "hosts":
		if len(rest) != 1 {
			return usageError(stderr, rest[0]+" takes no arguments")
		}
		list := map[string]func(*client.Client, io.Writer, string) error{"clusters": clusters, "hosts": hosts}[rest[0]]
		run = func(c *client.Client) error { return list(c, stdout, *output) }
	case "vms":
		var q, cluster, host, state string
		extra, err := subFlags("vms", rest[1:], func(fs *flag.FlagSet) {
			fs.StringVar(&q, "q", "", "")
			fs.StringVar(&cluster, "cluster", "", "")
			fs.StringVar(&host, "host", "", "")
			fs.StringVar(&state, "state", "", "")
		})
		if err == nil && len(extra) > 0 {
			err = errors.New("vms takes only flags")
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		run = func(c *client.Client) error { return vms(c, stdout, *output, vmsPath(q, cluster, host, state)) }
	case "vm":
		if len(rest) < 2 {
			return usageError(stderr, "vm needs show or an action")
		}
		action := rest[1]
		var wait time.Duration
		args, err := subFlags("vm "+action, rest[2:], func(fs *flag.FlagSet) {
			if action != "show" {
				fs.DurationVar(&wait, "wait", 0, "")
			}
		})
		switch {
		case err != nil:
		case action != "show" && !slices.Contains(powerActions, action):
			err = fmt.Errorf("vm: unknown action %q, use show or one of %s", action, strings.Join(powerActions, ", "))
		case len(args) != 1:
			err = fmt.Errorf("vm %s %w", action, errNeedsVM)
		case wait < 0:
			err = errors.New("-wait must not be negative")
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		if action == "show" {
			run = func(c *client.Client) error { return vmShow(c, stdout, args[0]) }
		} else {
			run = func(c *client.Client) error { return vmPower(c, stdout, *output, action, args[0], wait) }
		}
	case "command":
		var wait time.Duration
		args, err := subFlags("command", rest[1:], func(fs *flag.FlagSet) { fs.DurationVar(&wait, "wait", 0, "") })
		if err == nil && (len(args) != 1 || args[0] == "") {
			err = errors.New("command needs one command ID")
		}
		if err == nil && wait < 0 {
			err = errors.New("-wait must not be negative")
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		run = func(c *client.Client) error { return commandShow(c, stdout, *output, args[0], wait) }
	case "user":
		if len(rest) != 3 || rest[1] != "password" || rest[2] == "" {
			return usageError(stderr, "user needs password NAME, and the new password on stdin")
		}
		password, err := readPassword(stdin)
		if err != nil {
			return usageError(stderr, err.Error())
		}
		run = func(c *client.Client) error { return userPassword(c, stdout, *output, rest[2], password) }
	case "api":
		method, p, body, err := apiArgs(rest[1:], stdin)
		if err != nil {
			return usageError(stderr, err.Error())
		}
		run = func(c *client.Client) error {
			out, err := c.Do(method, p, body)
			// The body is printed on errors too: it is the server's explanation.
			if werr := emit(stdout, out); err == nil {
				err = werr
			}
			return err
		}
	case "get":
		switch {
		case len(rest) == 2 && rest[1] == "workloads":
			run = func(c *client.Client) error { return workloadsTable(c, stdout, *output) }
		case len(rest) == 3 && rest[1] == "workload" && rest[2] != "":
			run = func(c *client.Client) error { return workloadShow(c, stdout, rest[2]) }
		default:
			return usageError(stderr, "get needs workloads, or workload ID")
		}
	case "diff", "apply":
		var opts reconcileOpts
		var path string
		args, err := subFlags(rest[0], rest[1:], func(fs *flag.FlagSet) {
			fs.StringVar(&path, "f", "", "")
			fs.StringVar(&opts.manager, "manager", "", "")
			if rest[0] == "apply" {
				fs.BoolVar(&opts.prune, "prune", false, "")
				fs.BoolVar(&opts.force, "force", false, "")
			}
		})
		if err == nil && (path == "" || len(args) > 0) {
			err = fmt.Errorf("%s needs -f PATH and nothing after it", rest[0])
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		managerSet := opts.manager != ""
		if !managerSet {
			opts.manager = "svmmctl"
		}
		src, err := loadWorkloads(path)
		if err != nil {
			return refuseRun(stdout, stderr, *output, err.Error())
		}
		if src.GitOps != "" {
			opts.manager = "gitops:" + src.GitOps
			if rest[0] == "apply" {
				return refuseRun(stdout, stderr, *output, fmt.Sprintf("%s is the GitOps repository %q: use svmmctl diff, or let svmmctl gitops pull apply it", path, src.GitOps))
			}
		}
		if opts.prune && !src.Dir {
			return usageError(stderr, "-prune needs -f DIRECTORY: a single file is not the whole desired state")
		}
		if opts.prune && !managerSet {
			return usageError(stderr, "-prune needs -manager NAME: the default svmmctl is shared by every directory, so a prune would delete the workloads of the others")
		}
		opts.diff, opts.orphans = rest[0] == "diff", src.Dir
		run = func(c *client.Client) error { return reconcile(c, stdout, stderr, *output == "json", src.Files, opts) }
	case "delete":
		var path, manager string
		var force bool
		args, err := subFlags("delete", rest[1:], func(fs *flag.FlagSet) {
			fs.StringVar(&path, "f", "", "")
			fs.StringVar(&manager, "manager", "svmmctl", "")
			fs.BoolVar(&force, "force", false, "")
		})
		switch {
		case err != nil:
		case manager == "":
			err = errors.New("-manager must not be empty")
		case path != "" && len(args) == 0:
			if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
				err = errors.New("delete -f takes one file, not a directory")
			}
		case path == "" && len(args) == 2 && args[0] == "workload" && args[1] != "":
		default:
			err = errors.New("delete needs -f FILE, or workload ID")
		}
		if err != nil {
			return usageError(stderr, err.Error())
		}
		var ids []string
		names := map[string]string{}
		if path == "" {
			ids = args[1:]
		} else {
			src, err := loadWorkloads(path)
			if err != nil {
				return refuseRun(stdout, stderr, *output, err.Error())
			}
			if src.GitOps != "" {
				return refuseRun(stdout, stderr, *output, fmt.Sprintf("%s is in the gitops repository %q: remove the file from the repository instead", path, src.GitOps))
			}
			for _, f := range src.Files {
				ids = append(ids, f.ID)
				names[f.ID] = f.Name
			}
		}
		run = func(c *client.Client) error {
			return withOutput(stdout, func(stdout io.Writer) error {
				out := &sink{w: stdout, asJSON: *output == "json"}
				return out.finish(deleteChecked(c, out, stderr, ids, names, manager, force))
			})
		}
	case "gitops":
		return gitopsCmd(rest[1:], stdout, stderr, getenv, *output)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		return usageError(stderr, fmt.Sprintf("unknown command %q", rest[0]))
	}

	c, err := newClient(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "svmmctl:", err)
		return exitConfig
	}
	warnTokenFile(stderr, getenv)
	return report(stderr, run(c))
}

// report prints the message of err, when it has one, and returns its exit status.
func report(stderr io.Writer, err error) int {
	exit := asExit(err)
	if exit.msg != "" {
		fmt.Fprintln(stderr, "svmmctl:", exit.msg)
	}
	return exit.code
}

// refuseRun ends a diff, apply or delete before any request; with -o json it still prints the object.
func refuseRun(stdout, stderr io.Writer, output, msg string) int {
	return report(stderr, withOutput(stdout, func(stdout io.Writer) error {
		out := &sink{w: stdout, asJSON: output == "json"}
		return out.finish(&exitError{code: exitRefused, msg: msg})
	}))
}

func newClient(getenv func(string) string) (*client.Client, error) {
	return client.New(client.Config{
		Server: getenv("SVMM_SERVER"), Token: getenv("SVMM_TOKEN"),
		TokenFile: getenv("SVMM_TOKEN_FILE"), CAFile: getenv("SVMM_CA"),
	})
}

// warnTokenFile says so on stderr when the token file is readable by group or other; it never
// prints the token. It only warns: the file may be on a mount that cannot hold modes.
func warnTokenFile(stderr io.Writer, getenv func(string) string) {
	p := getenv("SVMM_TOKEN_FILE")
	if p == "" || getenv("SVMM_TOKEN") != "" {
		return
	}
	if info, err := os.Stat(p); err == nil && info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(stderr, "svmmctl: warning: %s is readable by group or other (mode %04o): chmod 600 it\n", p, info.Mode().Perm())
	}
}

func usageError(stderr io.Writer, msg string) int {
	fmt.Fprintf(stderr, "svmmctl: %s\n\n%s", msg, usage)
	return 2
}

func apiArgs(args []string, stdin io.Reader) (method, p string, body []byte, err error) {
	if len(args) != 2 && !(len(args) == 4 && args[2] == "-d" && args[3] == "-") {
		return "", "", nil, errors.New("api needs METHOD PATH, and -d - to send a JSON body from stdin")
	}
	method = strings.ToUpper(args[0])
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return "", "", nil, fmt.Errorf("method %q is not GET, POST, PUT, PATCH or DELETE", args[0])
	}
	p = args[1]
	if err := client.CheckPath(p); err != nil {
		return "", "", nil, err
	}
	if len(args) == 4 {
		if body, err = io.ReadAll(stdin); err != nil {
			return "", "", nil, err
		}
		if !json.Valid(body) {
			return "", "", nil, errors.New("the body on stdin is not valid JSON")
		}
	}
	return method, p, body, nil
}

func whoami(c *client.Client, stdout io.Writer, output string) error {
	out, err := c.Do("GET", "/me", nil)
	if err != nil {
		return err
	}
	if output == "json" {
		_, err = stdout.Write(out)
		return err
	}
	var me struct {
		User struct {
			Username string          `json:"username"`
			Role     string          `json:"role"`
			Clusters json.RawMessage `json:"clusters"`
			Via      string          `json:"via"`
			TokenID  string          `json:"token_id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(out, &me); err != nil {
		return fmt.Errorf("unexpected answer from /me: %w", err)
	}
	clusters := strings.Trim(string(me.User.Clusters), `"`)
	var list []string
	if json.Unmarshal(me.User.Clusters, &list) == nil {
		clusters = strings.Join(list, ",")
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "USER\tROLE\tCLUSTERS\tVIA\tTOKEN")
	fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", me.User.Username, me.User.Role, clusters, me.User.Via, me.User.TokenID)
	return tw.Flush()
}
