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

// An inherited git environment must not point the puller at another repository.
func TestGitopsPullIgnoresTheInheritedGitEnvironment(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	state := t.TempDir()
	_, pull := oneVM(t, state)
	pull = append(pull, "-once")
	other := t.TempDir()
	git(t, other, "init", "-q")
	mine := writeFile(t, other, "mine.txt", "not committed")
	inherited := map[string]string{"GIT_DIR": ".git", "GIT_WORK_TREE": "", "GIT_OBJECT_DIRECTORY": ".git/objects"}
	for k, v := range inherited {
		t.Setenv(k, filepath.Join(other, v))
	}
	for range 2 {
		if code, out, errs := svmmctl(t, env, pull...); code != 0 || len(f.wl) != 1 {
			t.Fatalf("pull: code=%d out=%q err=%q", code, out, errs)
		}
	}
	for k := range inherited {
		os.Unsetenv(k)
	}
	git(t, filepath.Join(state, "checkout"), "cat-file", "-e", "HEAD^{tree}")
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("a file outside the checkout is gone: %v", err)
	}
}

// A directory called checkout that the puller did not make is somebody's data.
func TestGitopsPullRefusesACheckoutItDidNotMake(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, checkout, remote string){
		"plain directory": func(t *testing.T, checkout, remote string) { os.Mkdir(checkout, 0o755) },
		"clone":           func(t *testing.T, checkout, remote string) { git(t, "", "clone", "-q", remote, checkout) },
		"symlink": func(t *testing.T, checkout, remote string) {
			if err := os.Symlink(t.TempDir(), checkout); err != nil {
				t.Skip(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			state := t.TempDir()
			_, pull := oneVM(t, state)
			checkout := filepath.Join(state, "checkout")
			prepare(t, checkout, pull[3])
			mine := writeFile(t, checkout, "mine.txt", "not committed")
			code, _, errs := svmmctl(t, fakeEnv(t, f), append(pull, "-once")...)
			if _, err := os.Stat(mine); err != nil || code != 5 || len(f.writes) != 0 || !strings.Contains(errs, checkout) {
				t.Fatalf("code=%d stat=%v err=%q", code, err, errs)
			}
		})
	}
}

// -branch main is the branch, also when the remote has a tag of that name.
func TestGitopsPullPrefersTheBranchToATag(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	state := t.TempDir()
	work, pull := oneVM(t, state)
	pull = append(pull, "-once")
	git(t, pull[3], "tag", "main", "main")
	for _, mem := range []int{2048, 4096} { // the first pull, then one that reuses the checkout
		writeFile(t, work, "web.yaml", wlYAML(idA, "web", mem))
		commit := push(t, work, "resize")
		if code, _, errs := svmmctl(t, env, pull...); code != 0 || readStatus(t, state).Commit != commit {
			t.Fatalf("%d: code=%d status=%+v want %s err=%q", mem, code, readStatus(t, state), commit, errs)
		}
	}
	git(t, pull[3], "update-ref", "-d", "refs/heads/main")
	for _, dir := range []string{state, t.TempDir()} {
		pull[7] = dir
		if code, _, _ := svmmctl(t, env, pull...); code != 1 {
			t.Fatalf("a tag was taken for the branch: code=%d", code)
		}
	}
}

// A disk that ignores case keeps one of the two files: the other workload must not look removed.
func TestGitopsPullRefusesNamesThatDifferOnlyInCase(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	writeFile(t, work, "vms/gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "vms/web.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, work, "other/x.yaml", "a: 1\n")
	push(t, work, "one vm")
	// Through the index: the disk of this test may ignore case too.
	add := func(name string) {
		blob := strings.TrimSpace(git(t, work, "hash-object", "-w", "vms/web.yaml"))
		git(t, work, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+name)
		git(t, work, "commit", "-q", "-m", name)
		git(t, work, "push", "-q", "origin", "main")
	}
	pull := []string{"gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", t.TempDir(), "-path", "vms", "-once"}
	add("other/X.yaml")
	if code, _, errs := svmmctl(t, env, pull...); code != 0 || f.wl[idA] == nil {
		t.Fatalf("outside -path: code=%d err=%q", code, errs)
	}
	add("vms/.github/ci.yml")
	add("vms/.github/CI.yml")
	if code, _, errs := svmmctl(t, env, pull...); code != 0 || f.wl[idA] == nil {
		t.Fatalf("hidden directory: code=%d err=%q", code, errs)
	}
	for _, name := range []string{"VMS/Web.yaml", "vms/Web.YAML"} {
		add(name)
		if code, _, errs := svmmctl(t, env, pull...); code != 5 || f.wl[idA] == nil || !strings.Contains(errs, "differ only in case") {
			t.Fatalf("%s: code=%d store=%v err=%q", name, code, f.wl, errs)
		}
		git(t, work, "update-index", "--force-remove", name)
	}
}

func TestGitopsPullWithoutGitSaysSo(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	code, _, errs := svmmctl(t, fakeEnv(t, newFake()), "gitops", "pull", "-repo", "https://git.example.com/x.git", "-repo-id", "lab", "-state", t.TempDir(), "-once")
	if code != 3 || !strings.Contains(errs, "needs git") || strings.Contains(errs, "branch") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

// A submodule is an empty directory in the checkout: its workloads must not look removed.
func TestGitopsPullRefusesASubmodule(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	remote, work := gitopsRepo(t)
	state := t.TempDir()
	writeFile(t, work, "vms/gitops.yaml", "repo_id: lab\n")
	writeFile(t, work, "vms/web.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, work, "vms/db/db.yaml", wlYAML(idB, "db", 1024))
	writeFile(t, work, "other/x.txt", "outside -path")
	commit := push(t, work, "two vms")
	pull := func(path string) (int, string) {
		code, _, errs := svmmctl(t, env, "gitops", "pull", "-repo", remote, "-repo-id", "lab", "-state", state, "-path", path, "-once")
		return code, errs
	}
	submodule := func(dir string) {
		git(t, work, "rm", "-q", "-r", dir)
		git(t, work, "update-index", "--add", "--cacheinfo", "160000,"+commit+","+dir)
		git(t, work, "commit", "-q", "-m", "submodule")
		git(t, work, "push", "-q", "origin", "main")
	}
	submodule("other")
	if code, errs := pull("vms"); code != 0 || len(f.wl) != 2 {
		t.Fatalf("a submodule outside -path: code=%d err=%q", code, errs)
	}
	submodule("vms/db")
	for _, path := range []string{"vms", "vms/db", "."} {
		if code, errs := pull(path); code != 5 || f.wl[idB] == nil || !strings.Contains(errs, "submodule") {
			t.Fatalf("-path %s: code=%d store=%v err=%q", path, code, f.wl, errs)
		}
	}
}

// A signal ends a round that waits for the server, in the loop (exit 0) and with -once (exit 1):
// no other write is sent and the round is recorded as failed.
func TestASignalStopsTheRoundInFlight(t *testing.T) {
	for want, args := range [][]string{nil, {"-once"}} {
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
		state := t.TempDir()
		work, pull := oneVM(t, state)
		writeFile(t, work, "db.yaml", wlYAML(idB, "db", 1024))
		commit := push(t, work, "two vms")
		writeFile(t, state, "status.json", `{"exit":0}`) // the round before

		done := make(chan int, 1)
		go func() {
			code, _, _ := svmmctl(t, getenv, append(pull, args...)...)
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
			if code != want || len(puts) != 0 {
				t.Fatalf("%v: code=%d, %d more writes", args, code, len(puts))
			}
			if s := readStatus(t, state); s.Exit != 1 || s.Commit != commit {
				t.Fatalf("%v: status %+v", args, s)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the round went on after SIGTERM")
		}
	}
}

// A link called checkout.owner is no marker: nothing is written through it and nothing is removed.
func TestGitopsPullRefusesAMarkerThatIsALink(t *testing.T) {
	for _, withCheckout := range []bool{false, true} {
		f := newFake()
		state := t.TempDir()
		_, pull := oneVM(t, state)
		target := filepath.Join(t.TempDir(), "target")
		if err := os.Symlink(target, filepath.Join(state, "checkout.owner")); err != nil {
			t.Skip(err)
		}
		mine := filepath.Join(state, "checkout", "mine.txt")
		if withCheckout {
			os.WriteFile(target, nil, 0o600)
			writeFile(t, state, "checkout/mine.txt", "not committed")
		}
		code, _, errs := svmmctl(t, fakeEnv(t, f), append(pull, "-once")...)
		_, targetErr := os.Stat(target)
		_, mineErr := os.Stat(mine)
		if code != 5 || len(f.writes) != 0 || (targetErr == nil) != withCheckout || (mineErr == nil) != withCheckout || !strings.Contains(errs, "checkout.owner") {
			t.Fatalf("checkout %v: code=%d target=%v mine=%v err=%q", withCheckout, code, targetErr, mineErr, errs)
		}
	}
}

// What a killed git leaves behind does not stop the next round; a remote that is down does not
// cost the checkout.
func TestGitopsPullRepairsABrokenCheckout(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	state := t.TempDir()
	_, pull := oneVM(t, state)
	pull = append(pull, "-once")
	gitDir := filepath.Join(state, "checkout", ".git")
	for name, damage := range map[string]func(){
		"stale lock":    func() { writeFile(t, gitDir, "index.lock", "") },
		"half-made git": func() { os.RemoveAll(gitDir); os.Mkdir(gitDir, 0o755) },
	} {
		svmmctl(t, env, pull...)
		damage()
		if code, _, errs := svmmctl(t, env, pull...); code != 0 {
			t.Errorf("%s: code=%d err=%q", name, code, errs)
			os.RemoveAll(filepath.Join(state, "checkout"))
		}
	}
	kept := writeFile(t, gitDir, "kept", "")
	pull[3] += ".gone"
	code, _, _ := svmmctl(t, env, pull...)
	if _, err := os.Stat(kept); code != 1 || err != nil {
		t.Errorf("a failed fetch: code=%d, checkout kept: %v", code, err)
	}
}
