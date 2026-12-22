package cli_test

import (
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
