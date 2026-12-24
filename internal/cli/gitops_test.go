package cli_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests use the helpers of gitops_pull_test.go and workloads_api_test.go.

func TestGitopsPullLoopStopsOnASignal(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	writeFile(t, work, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	push(t, work, "one vm")
	state := t.TempDir()

	done := make(chan int)
	go func() {
		code, _, _ := svmmctl(t, env, "gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-interval", "10ms")
		done <- code
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(state, "status.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no round recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || f.wl[idA] == nil {
			t.Fatalf("code=%d store=%v", code, f.wl)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not stop on SIGTERM")
	}
}

func TestGitopsPullRefusesBadValues(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	for _, args := range [][]string{
		{"-repo", "--upload-pack=touch /tmp/x", "-repo-id", "lab"},
		{"-repo", "r", "-repo-id", "lab", "-branch", "--upload-pack=x"},
		{"-repo", "r", "-repo-id", "lab", "-branch", "a..b"},
		{"-repo", "r", "-repo-id", "lab", "-branch", "a:b"},
		{"-repo", "r", "-repo-id", "lab", "-path", "../x"},
		{"-repo", "r", "-repo-id", "lab", "-path", "/etc"},
		{"-repo", "r", "-repo-id", "lab", "-interval", "0s"},
		{"-repo", "r"},
		{"-repo", "r", "-repo-id", "Lab"},
		{"-branch", "main", "-repo-id", "lab"},
	} {
		state := filepath.Join(t.TempDir(), "state")
		code, _, _ := svmmctl(t, env, append(append([]string{"gitops", "pull"}, args...), "-state", state, "-once")...)
		if _, err := os.Stat(state); code != 2 || err == nil {
			t.Fatalf("%v: code=%d, state dir made: %v", args, code, err == nil)
		}
	}
}

func TestGitopsPullHidesTheTokenOfAURLThatDoesNotParse(t *testing.T) {
	state := t.TempDir()
	code, out, errs := svmmctl(t, fakeEnv(t, newFake()), "gitops", "pull", "-repo", "https://bot:s3cr3t@127.0.0.1:1/x%zz.git", "-repo-id", "lab", "-state", state, "-once")
	b, _ := os.ReadFile(filepath.Join(state, "status.json"))
	if code != 1 || strings.Contains(out+errs+string(b), "s3cr3t") {
		t.Fatalf("code=%d out=%q err=%q status=%s", code, out, errs, b)
	}
}

func TestGitopsPullKeepsTheTokenOfTheRepoURLOutOfSight(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	state := t.TempDir()
	code, out, errs := svmmctl(t, env, "gitops", "pull", "-repo", "https://bot:s3cr3t@127.0.0.1:1/x.git", "-repo-id", "lab", "-state", state, "-once")
	b, _ := os.ReadFile(filepath.Join(state, "status.json"))
	if code != 1 || strings.Contains(out+errs+string(b), "s3cr3t") || readStatus(t, state).Commit != "" {
		t.Fatalf("code=%d out=%q err=%q status=%s", code, out, errs, b)
	}
	code, out, _ = svmmctl(t, func(string) string { return "" }, "-o", "json", "gitops", "status", "-state", state)
	if code != 0 || !strings.Contains(out, `"repo": "https://127.0.0.1:1/x.git"`) {
		t.Fatalf("status -o json: code=%d out=%q", code, out)
	}
}

// oneVM pushes a repository with idA and returns the pull command for it.
func oneVM(t *testing.T, state string) (work string, pull []string) {
	t.Helper()
	remote, work := gitopsRepo(t)
	writeFile(t, work, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, work, ".gitignore", "ignored.yaml\n")
	push(t, work, "one vm")
	return work, []string{"gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state}
}

// Only what the commit holds is applied: files left in the reused checkout are not.
func TestGitopsPullDropsFilesThatAreNotInTheCommit(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	state := t.TempDir()
	_, pull := oneVM(t, state)
	pull = append(pull, "-once")
	if code, _, errs := svmmctl(t, env, pull...); code != 0 {
		t.Fatalf("first pull: %d %s", code, errs)
	}
	checkout := filepath.Join(state, "checkout")
	writeFile(t, checkout, "old.yaml", wlYAML(idB, "old", 1024))
	writeFile(t, checkout, "ignored.yaml", wlYAML(idC, "ignored", 1024))
	writeFile(t, checkout, "nested/x.yaml", wlYAML("bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeeeeeee", "nested", 1024))
	git(t, filepath.Join(checkout, "nested"), "init", "-q")
	if code, out, errs := svmmctl(t, env, pull...); code != 0 || len(f.wl) != 1 {
		t.Fatalf("second pull: code=%d store=%v out=%q err=%q", code, f.wl, out, errs)
	}
}

// The puller cleans its own checkout and nothing else, whatever GIT_DIR it inherits and wherever
// a symlink in the state directory points.
func TestGitopsPullCleansOnlyItsCheckout(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	state := t.TempDir()
	_, pull := oneVM(t, state)
	pull = append(pull, "-once")

	other := t.TempDir()
	git(t, other, "clone", "-q", pull[3], ".")
	mine := writeFile(t, other, "mine.txt", "not committed")
	if err := os.Symlink(other, filepath.Join(state, "checkout")); err != nil {
		t.Skip(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	for range 2 {
		if code, out, errs := svmmctl(t, env, pull...); code != 0 || len(f.wl) != 1 {
			t.Fatalf("pull: code=%d out=%q err=%q", code, out, errs)
		}
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("a file outside the checkout is gone: %v", err)
	}
}

// A signal ends a round that waits for the server; no other write is sent.
func TestASignalStopsTheRoundInFlight(t *testing.T) {
	f := newFake()
	puts := make(chan struct{}, 10)
	release := make(chan struct{})
	getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			puts <- struct{}{}
			<-release
		}
		f.ServeHTTP(w, r)
	})
	t.Cleanup(func() { close(release) }) // before the server's own Close
	work, pull := oneVM(t, t.TempDir())
	writeFile(t, work, "db.yaml", wlYAML(idB, "db", 1024))
	push(t, work, "two vms")

	done := make(chan int, 1)
	go func() {
		code, _, _ := svmmctl(t, getenv, pull...)
		done <- code
	}()
	select {
	case <-puts:
	case <-time.After(10 * time.Second):
		t.Fatal("no PUT")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || len(puts) != 0 {
			t.Fatalf("code=%d, %d more writes", code, len(puts))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the round went on after SIGTERM")
	}
}
