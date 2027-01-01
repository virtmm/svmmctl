package cli_test

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests use the fake server of workloads_api_test.go.

func TestUnknownKeyIsNamedInPlainWords(t *testing.T) {
	f := newFake()
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024)+"placement2: x\n")
	code, _, errs := svmmctl(t, fakeEnv(t, f), "diff", "-f", dir)
	if code != 5 || !strings.Contains(errs, "a.yaml") || !strings.Contains(errs, "placement2 is not an allowed key") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestNestedUnknownKeyIsRefused(t *testing.T) {
	f := newFake()
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", strings.Replace(wlYAML(idA, "web", 1024), "pinned: h1", "pinned: h1\n  pinnned: h2", 1))
	if code, _, errs := svmmctl(t, fakeEnv(t, f), "apply", "-f", dir); code != 5 || !strings.Contains(errs, "pinnned") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestTwoDocumentsInOneFileAreRefused(t *testing.T) {
	f := newFake()
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024)+"---\n"+wlYAML(idB, "db", 1024))
	if code, _, _ := svmmctl(t, fakeEnv(t, f), "apply", "-f", dir); code != 5 || len(f.writes) != 0 {
		t.Fatalf("code=%d writes=%v", code, f.writes)
	}
}

func TestARefusalWinsOverChangesInDiff(t *testing.T) {
	f := newFake()
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, dir, "b.yaml", wlYAML(idB, "db", 1024))
	f.seed(idB, "someone", map[string]any{"name": "db"})
	code, out, _ := svmmctl(t, fakeEnv(t, f), "diff", "-f", dir)
	if code != 5 || !strings.Contains(out, idA+" web: create") || !strings.Contains(out, "managed by someone") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestDiffUnderAnotherManagerSeesItsOwnOrphans(t *testing.T) {
	f := newFake()
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idB, "team", map[string]any{"name": "old"})
	f.seed(idC, "svmmctl", map[string]any{"name": "mine"})
	code, out, _ := svmmctl(t, fakeEnv(t, f), "diff", "-manager", "team", "-f", dir)
	if code != 4 || !strings.Contains(out, idB+" old: orphan") || strings.Contains(out, idC) {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestSingleFileApplyAndUsage(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	p := writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	if code, out, _ := svmmctl(t, env, "apply", "-f", p); code != 0 || out != idA+" web: created\n" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	for _, args := range [][]string{{"apply"}, {"apply", "-f", p, "extra"}, {"delete", "-f", dir}, {"delete"}, {"get"}, {"diff", "-prune", "-f", p}} {
		if code, _, _ := svmmctl(t, env, args...); code != 2 {
			t.Fatalf("%v: code=%d", args, code)
		}
	}
}

func TestASingleFileHasNoOrphansAndCannotPrune(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	p := writeFile(t, t.TempDir(), "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idB, "svmmctl", map[string]any{"name": "db"})
	f.seed(idC, "svmmctl", map[string]any{"name": "cache"})

	if code, _, _ := svmmctl(t, env, "apply", "-prune", "-f", p); code != 2 || len(f.writes) != 0 {
		t.Fatalf("-prune with a file: code=%d writes=%v", code, f.writes)
	}
	code, out, _ := svmmctl(t, env, "apply", "-f", p)
	if code != 0 || strings.Contains(out, "orphan") || f.wl[idB] == nil || f.wl[idC] == nil {
		t.Fatalf("apply a file: code=%d out=%q", code, out)
	}
	if code, out, _ := svmmctl(t, env, "diff", "-f", p); code != 0 || strings.Contains(out, "orphan") {
		t.Fatalf("diff a file: code=%d out=%q", code, out)
	}
}

func TestGitOpsIsFoundInAParentDirectory(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	repo := t.TempDir()
	writeFile(t, repo, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, repo, ".git/HEAD", "ref: refs/heads/main\n")
	p := writeFile(t, repo, "vms/web.yaml", wlYAML(idA, "web", 1024))

	for _, target := range []string{filepath.Dir(p), p} {
		if code, _, errs := svmmctl(t, env, "apply", "-force", "-f", target); code != 5 || len(f.writes) != 0 || !strings.Contains(errs, "diff") {
			t.Fatalf("apply -f %s: code=%d err=%q", target, code, errs)
		}
	}
	if code, out, errs := svmmctl(t, env, "diff", "-f", repo); code != 4 || !strings.Contains(out, idA+" web: create") {
		t.Fatalf("diff: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestGitOpsSearchStopsAtTheGitDirectory(t *testing.T) {
	f := newFake()
	outer := t.TempDir()
	writeFile(t, outer, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, outer, "proj/.git/HEAD", "ref: refs/heads/main\n")
	p := writeFile(t, outer, "proj/a.yaml", wlYAML(idA, "web", 1024))
	if code, _, errs := svmmctl(t, fakeEnv(t, f), "apply", "-f", p); code != 0 || f.wl[idA].ManagedBy != "svmmctl" {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestDotDirectoriesAreNotWorkloads(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "vms/web.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, dir, ".github/workflows/ci.yml", "on: push\njobs: {}\n")
	writeFile(t, dir, ".hidden/b.yaml", wlYAML(idB, "db", 1024))
	code, out, errs := svmmctl(t, env, "apply", "-f", dir)
	if code != 0 || len(f.wl) != 1 || f.wl[idA] == nil {
		t.Fatalf("code=%d store=%v out=%q err=%q", code, f.wl, out, errs)
	}
}

// The server stores the spec as sent, so a key with null is not the same as no key.
func TestAnExplicitNullIsAChange(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	p := writeFile(t, t.TempDir(), "a.yaml", "id: "+idA+"\nname: web\nvnc: null\n")
	f.seed(idA, "svmmctl", map[string]any{"name": "web"})
	if code, out, _ := svmmctl(t, env, "diff", "-f", p); code != 4 || !strings.Contains(out, "vnc") {
		t.Fatalf("diff: code=%d out=%q", code, out)
	}
	svmmctl(t, env, "apply", "-f", p)
	if code, out, _ := svmmctl(t, env, "diff", "-f", p); code != 0 {
		t.Fatalf("diff after apply: code=%d out=%q", code, out)
	}
}

// The workloads below a marker belong to that repository: applied from above, they would get
// the plain manager.
func TestGitOpsMarkerBelowTheRootIsRefused(t *testing.T) {
	for _, marker := range []string{"gitops.yaml", "gitops.yml"} {
		f := newFake()
		env := fakeEnv(t, f)
		// svmmctl resolves symlinks (/var is one on macOS), so the expected paths must be too.
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "web.yaml", wlYAML(idA, "web", 1024))
		writeFile(t, dir, ".hidden/"+marker, "repo_id: hidden\n")
		if code, _, errs := svmmctl(t, env, "diff", "-f", dir); code != 4 {
			t.Fatalf("a marker in a hidden directory: code=%d err=%q", code, errs)
		}
		p := writeFile(t, dir, "team/vms/"+marker, "repo_id: lab\n")
		writeFile(t, dir, "team/vms/db.yaml", wlYAML(idB, "db", 1024))
		for _, cmd := range []string{"diff", "apply"} {
			code, _, errs := svmmctl(t, env, cmd, "-f", dir)
			if code != 5 || len(f.writes) != 0 || !strings.Contains(errs, p) || !strings.Contains(errs, "svmmctl diff -f "+filepath.Dir(p)) {
				t.Errorf("%s: code=%d writes=%v err=%q", cmd, code, f.writes, errs)
			}
		}
		if code, out, errs := svmmctl(t, env, "diff", "-f", filepath.Dir(p)); code != 4 || !strings.Contains(out, "db: create") {
			t.Errorf("diff in the repository: code=%d out=%q err=%q", code, out, errs)
		}
		asDir := t.TempDir()
		writeFile(t, asDir, "sub/"+marker+"/web.yaml", wlYAML(idA, "web", 1024))
		if code, _, errs := svmmctl(t, env, "diff", "-f", asDir); code != 5 || !strings.Contains(errs, marker) {
			t.Errorf("a directory called %s: code=%d err=%q", marker, code, errs)
		}
	}
}

// Reading a FIFO waits for a writer that may never come.
func TestAFIFOIsRefused(t *testing.T) {
	for _, name := range []string{"gitops.yaml", "a.yaml"} {
		dir := t.TempDir()
		fifo := filepath.Join(dir, name)
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skip(err)
		}
		for _, path := range []string{dir, fifo} {
			var code int
			var errs string
			done := make(chan struct{})
			go func() {
				defer close(done)
				code, _, errs = svmmctl(t, func(string) string { return "" }, "diff", "-f", path)
			}()
			select {
			case <-done:
				if code != 5 || !strings.Contains(errs, name+" is not a regular file") {
					t.Errorf("%s: code=%d err=%q", path, code, errs)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: hangs", path)
			}
		}
	}
}

// What is checked is what is sent: a value that YAML reads as another type is not converted.
func TestAValueOfAnotherTypeIsRefused(t *testing.T) {
	head := "id: " + idA + "\n"
	for body, want := range map[string]string{
		"name: 123\n":                                                      "name is not text: put it in quotes",
		"name: web\nos_variant: true\n":                                    "os_variant is not text",
		"name: web\npool: 2026-12-25\n":                                    "pool is not text",
		"name: web\nplacement:\n  pinned: 1.5\n":                           "placement.pinned is not text",
		"name: web\ncloud_init:\n  user_data: 0x10\n":                      "cloud_init.user_data is not text",
		"name: web\nplacement:\n  host_selector:\n    since: 2026-12-25\n": "placement.host_selector.since is not text: put it in quotes",
		"name: web\ntuning:\n  a:\n    - b: 2026-12-25\n":                  "tuning.a.0.b is not text",
		"name: web\ntuning:\n  a: [1, true, 2.5]\n":                        "",
		"name: web\nvnc: yes\n":                                            "vnc is not true or false",
		"name: web\nvcpus: 2.5\n":                                          "vcpus is not a whole number",
		"name: web\nrestart_grace: -0.5\n":                                 "restart_grace is not a whole number",
		"name: \"123\"\nvcpus: 2.0\nvnc: true\npool: null\n":               "",
	} {
		f := newFake()
		p := writeFile(t, t.TempDir(), "a.yaml", head+body)
		code, _, errs := svmmctl(t, fakeEnv(t, f), "apply", "-f", p)
		if want == "" {
			if code != 0 || f.wl[idA] == nil {
				t.Errorf("%q: code=%d err=%q", body, code, errs)
			}
		} else if code != 5 || len(f.writes) != 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: code=%d writes=%v err=%q", body, code, f.writes, errs)
		}
	}
}
