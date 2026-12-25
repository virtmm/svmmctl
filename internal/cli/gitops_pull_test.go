package cli_test

// Tests of svmmctl gitops pull/status. Uses the fake Workloads server of workloads_api_test.go.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitopsRepo makes a bare repo (the remote) and a work tree to commit to it.
func gitopsRepo(t *testing.T) (remote, work string) {
	t.Helper()
	base := t.TempDir()
	remote, work = filepath.Join(base, "remote.git"), filepath.Join(base, "work")
	git(t, base, "init", "-q", "--bare", "-b", "main", remote)
	git(t, base, "clone", "-q", remote, work)
	git(t, work, "checkout", "-q", "-b", "main")
	return remote, work
}

func push(t *testing.T, work, msg string) string {
	t.Helper()
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", msg)
	git(t, work, "push", "-q", "origin", "main")
	return git(t, work, "rev-parse", "HEAD")
}

type gitopsStatus struct {
	Commit string `json:"commit"`
	Exit   int    `json:"exit"`
	At     string `json:"at"`
}

func readStatus(t *testing.T, state string) gitopsStatus {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, "status.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s gitopsStatus
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("status.json: %v: %s", err, b)
	}
	return s
}

func TestGitopsPullAppliesTheBranchAndPrunes(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	state := t.TempDir()
	writeFile(t, work, "vms/gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "vms/web.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, work, "vms/db.yaml", wlYAML(idB, "db", 1024))
	writeFile(t, work, "README.md", "outside -path")
	first := push(t, work, "two vms")
	f.seed(idC, "gitops:other", map[string]any{"name": "theirs"})

	pull := []string{"gitops", "pull", "-repo", remote, "-repo-id", "lab", "-branch", "main", "-path", "vms", "-state", state, "-once"}
	code, out, errs := svmmctl(t, env, pull...)
	if code != 0 || len(f.wl) != 3 || f.wl[idA].ManagedBy != "gitops:lab" || f.wl[idB].ManagedBy != "gitops:lab" {
		t.Fatalf("first pull: code=%d store=%v out=%q err=%q", code, f.wl, out, errs)
	}
	if s := readStatus(t, state); s.Commit != first || s.Exit != 0 || s.At == "" {
		t.Fatalf("status after first pull: %+v", s)
	}

	// A change and a removal in git: one update, one prune; the other repo's workload stays.
	writeFile(t, work, "vms/web.yaml", wlYAML(idA, "web", 2048))
	os.Remove(filepath.Join(work, "vms/db.yaml"))
	second := push(t, work, "resize web, drop db")
	code, out, errs = svmmctl(t, env, pull...)
	if code != 0 || f.wl[idB] != nil || f.wl[idC] == nil || f.wl[idA].Spec["memory_mib"] != float64(2048) {
		t.Fatalf("second pull: code=%d store=%v out=%q err=%q", code, f.wl, out, errs)
	}
	if s := readStatus(t, state); s.Commit != second {
		t.Fatalf("status after second pull: %+v", s)
	}

	code, out, _ = svmmctl(t, env, "gitops", "status", "-state", state)
	if code != 0 || !strings.Contains(out, second[:7]) {
		t.Fatalf("gitops status: code=%d out=%q", code, out)
	}
}

func TestGitopsPullNeedsAGitopsFile(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	push(t, work, "no gitops.yaml")
	state := t.TempDir()

	code, _, errs := svmmctl(t, env, "gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-once")
	if code != 5 || len(f.writes) != 0 || !strings.Contains(errs, "gitops.yaml") {
		t.Fatalf("code=%d writes=%v err=%q", code, f.writes, errs)
	}
	if s := readStatus(t, state); s.Exit != 5 {
		t.Fatalf("a refused round is recorded too: %+v", s)
	}
}

func TestGitopsPullRefusesASecondPuller(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	writeFile(t, work, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	push(t, work, "one vm")
	state := t.TempDir()

	lock, err := os.OpenFile(filepath.Join(state, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	code, _, errs := svmmctl(t, env, "gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-once")
	if code != 5 || len(f.writes) != 0 || !strings.Contains(errs, "another") {
		t.Fatalf("code=%d writes=%v err=%q", code, f.writes, errs)
	}
}

func TestGitopsPullServerDownIsRecorded(t *testing.T) {
	f := newFake()
	f.failAll = true
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	writeFile(t, work, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	commit := push(t, work, "one vm")
	state := t.TempDir()

	if code, _, _ := svmmctl(t, env, "gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-once"); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if s := readStatus(t, state); s.Exit != 1 || s.Commit != commit {
		t.Fatalf("status: %+v", s)
	}
}

func TestGitopsStatusWithoutARound(t *testing.T) {
	if code, _, _ := svmmctl(t, func(string) string { return "" }, "gitops", "status", "-state", t.TempDir()); code != 1 {
		t.Fatalf("code=%d", code)
	}
}

// The repository must not choose whose workloads the prune deletes: a gitops.yaml that names
// another repo_id than -repo-id refuses the round and touches nothing.
func TestGitopsPullRefusesAnotherRepoID(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	writeFile(t, work, "gitops.yaml", "repo_id: other\n")
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	push(t, work, "claims another repo")
	f.seed(idC, "gitops:other", map[string]any{"name": "theirs"})
	state := t.TempDir()

	code, _, errs := svmmctl(t, env, "gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-once")
	if code != 5 || len(f.writes) != 0 || f.wl[idC] == nil || !strings.Contains(errs, "-repo-id") {
		t.Fatalf("code=%d writes=%v err=%q", code, f.writes, errs)
	}
}

// A repository with only its marker is refused, also when it owns nothing yet, and so is a
// marker below the root.
func TestGitopsPullRefusesNoWorkloadsAndANestedMarker(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	state := t.TempDir()
	pull := []string{"gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-once"}
	writeFile(t, work, "gitops.yaml", "repo_id: lab\n")
	push(t, work, "only the marker")
	if code, _, errs := svmmctl(t, env, pull...); code != 5 || !strings.Contains(errs, "no workload files") {
		t.Fatalf("only the marker: code=%d err=%q", code, errs)
	}
	writeFile(t, work, "web.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, work, "sub/gitops.yaml", "repo_id: other\n")
	push(t, work, "a marker below the root")
	if code, _, errs := svmmctl(t, env, pull...); code != 5 || len(f.writes) != 0 || !strings.Contains(errs, "sub/gitops.yaml") {
		t.Fatalf("a marker below the root: code=%d writes=%v err=%q", code, f.writes, errs)
	}
}
