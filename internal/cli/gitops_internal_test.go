package cli

import (
	"context"
	"os/exec"
	"path/filepath"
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
