package cli_test

// Tests that svmmctl never deletes workloads by mistake.

import (
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/virtmm/svmmctl/internal/cli"
	"github.com/virtmm/svmmctl/internal/fakeapi"
)

const psID = "0b3f1c2e-1111-4222-8333-944455556666"

func psEnv(t *testing.T) func(string) string {
	t.Helper()
	srv := httptest.NewTLSServer(fakeapi.New("tok"))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	vars := map[string]string{"SVMM_SERVER": srv.URL, "SVMM_TOKEN": "tok", "SVMM_CA": ca}
	return func(k string) string { return vars[k] }
}

func psRun(getenv func(string) string, args ...string) (int, string, string) {
	var out, errb strings.Builder
	code := cli.Run(args, strings.NewReader(""), &out, &errb, getenv)
	return code, out.String(), errb.String()
}

func psFile(t *testing.T, dir, name string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, name), []byte("id: "+psID+"\nname: db\nmemory_mib: 512\nvcpus: 1\n"), 0o600)
}

func psExists(t *testing.T, getenv func(string) string) bool {
	t.Helper()
	code, _, _ := psRun(getenv, "get", "workload", psID)
	return code == 0
}

// An empty desired state is far more often a wrong path or a broken commit than a wish to
// delete everything: prune must refuse it (exit 5) and delete nothing.
func TestPruneRefusesAnEmptyDesiredState(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.yaml")
	if code, _, errs := psRun(getenv, "apply", "-f", dir); code != 0 {
		t.Fatalf("apply: %d %s", code, errs)
	}
	os.Remove(filepath.Join(dir, "db.yaml"))
	code, _, errs := psRun(getenv, "apply", "-prune", "-manager", "svmmctl", "-f", dir)
	if code != 5 || !strings.Contains(errs, "no workload files") {
		t.Fatalf("empty prune: code=%d err=%q", code, errs)
	}
	if !psExists(t, getenv) {
		t.Fatal("the workload was deleted")
	}
	// Also when the manager owns nothing: the path is as wrong.
	code, _, errs = psRun(getenv, "apply", "-prune", "-manager", "nobody", "-f", dir)
	if code != 5 || !strings.Contains(errs, "no workload files") {
		t.Fatalf("empty prune of an empty manager: code=%d err=%q", code, errs)
	}
}

// delete respects managed_by like apply: another manager's workload needs -force.
func TestDeleteRefusesAnotherManager(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.yaml")
	if code, _, errs := psRun(getenv, "apply", "-manager", "someone", "-f", dir); code != 0 {
		t.Fatalf("apply: %d %s", code, errs)
	}
	if code, _, errs := psRun(getenv, "delete", "workload", psID); code != 5 || !strings.Contains(errs+"", "someone") {
		t.Fatalf("delete other manager: code=%d err=%q", code, errs)
	}
	if !psExists(t, getenv) {
		t.Fatal("deleted without -force")
	}
	if code, _, errs := psRun(getenv, "delete", "-manager", "someone", "workload", psID); code != 0 {
		t.Fatalf("delete own: code=%d err=%q", code, errs)
	}
	psRun(getenv, "apply", "-manager", "someone", "-f", dir)
	if code, _, errs := psRun(getenv, "delete", "-force", "workload", psID); code != 0 || psExists(t, getenv) {
		t.Fatalf("delete -force: code=%d err=%q", code, errs)
	}
}

// A file in a gitops repository is deleted by removing it from git, not by hand.
func TestDeleteRefusesAGitOpsFile(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "gitops.yaml"), []byte("repo_id: lab\n"), 0o600)
	psFile(t, dir, "db.yaml")
	code, _, errs := psRun(getenv, "delete", "-f", filepath.Join(dir, "db.yaml"))
	if code != 5 || !strings.Contains(errs, "gitops") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

// A file that is skipped is pruned: no workload file may be skipped silently.
func TestUpperCaseExtensionIsAWorkload(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.YAML")
	if code, out, errs := psRun(getenv, "diff", "-f", dir); code != 4 || !strings.Contains(out, "db: create") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestSymlinkedDirectoryIsRefused(t *testing.T) {
	getenv := psEnv(t)
	dir, other := t.TempDir(), t.TempDir()
	psFile(t, other, "db.yaml")
	if err := os.Symlink(other, filepath.Join(dir, "more")); err != nil {
		t.Skip(err)
	}
	if code, _, errs := psRun(getenv, "diff", "-f", dir); code != 5 || !strings.Contains(errs, "symlink") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

type psBrokenPipe struct{}

func (psBrokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// A lost answer must not exit 0, for the workload and gitops commands too.
func TestWorkloadOutputErrorsAreErrors(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.yaml")
	state := t.TempDir()
	os.WriteFile(filepath.Join(state, "status.json"), []byte(`{"repo":"r","exit":0,"lines":["x"]}`), 0o600)
	for _, args := range [][]string{
		{"apply", "-f", dir},
		{"get", "workloads"},
		{"gitops", "status", "-state", state},
		{"-o", "json", "gitops", "status", "-state", state},
	} {
		var errb strings.Builder
		if code := cli.Run(args, strings.NewReader(""), psBrokenPipe{}, &errb, getenv); code != 1 {
			t.Errorf("%v: code=%d err=%q", args, code, errb.String())
		}
	}
}

// Two directories applied with the default manager share it: a prune of one must not delete
// the other's workloads. -prune without -manager is a usage error, and with one it deletes only
// that manager's workloads.
func TestPruneNeedsAnExplicitManager(t *testing.T) {
	getenv := psEnv(t)
	teamB, teamA := t.TempDir(), t.TempDir()
	psFile(t, teamB, "db.yaml")
	if code, _, errs := psRun(getenv, "apply", "-f", teamB); code != 0 {
		t.Fatalf("apply team B: %d %s", code, errs)
	}
	os.WriteFile(filepath.Join(teamA, "web.yaml"), []byte("id: 0b3f1c2e-2222-4222-8333-944455556666\nname: web\nmemory_mib: 512\nvcpus: 1\n"), 0o600)
	code, _, errs := psRun(getenv, "apply", "-prune", "-f", teamA)
	if code != 2 || !strings.Contains(errs, "-manager") || !psExists(t, getenv) {
		t.Fatalf("prune without -manager: code=%d err=%q", code, errs)
	}
	if code, _, errs := psRun(getenv, "apply", "-prune", "-manager", "team-a", "-f", teamA); code != 0 || !psExists(t, getenv) {
		t.Fatalf("prune of team-a deleted team B's workload: code=%d err=%q", code, errs)
	}
}

// A symlink whose target cannot be read may stand for a directory of workloads: skipping it
// would prune them.
func TestBrokenSymlinkIsRefused(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.yaml")
	if err := os.Symlink("missing-directory", filepath.Join(dir, "more")); err != nil {
		t.Skip(err)
	}
	if code, _, errs := psRun(getenv, "diff", "-f", dir); code != 5 || !strings.Contains(errs, "more") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

// A workload made by someone else between the GET (404) and the DELETE must stay: with no
// generation read there is nothing to delete.
func TestDeleteOfAMissingWorkloadSendsNoDelete(t *testing.T) {
	f := newFake()
	getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
		f.ServeHTTP(w, r)
		if r.Method == "GET" && f.wl[idA] == nil {
			f.seed(idA, "someone", map[string]any{"name": "new"})
		}
	})
	code, _, errs := svmmctl(t, getenv, "delete", "workload", idA)
	if code != 1 || f.wl[idA] == nil || len(f.writes) != 0 || !strings.Contains(errs, "no such workload") {
		t.Fatalf("code=%d writes=%v err=%q", code, f.writes, errs)
	}
}

// A commit that replaces A with B must not delete A when B was not made.
func TestPruneKeepsOrphansWhenAWorkloadWasNotApplied(t *testing.T) {
	for status, want := range map[int]int{422: 5, 500: 1} {
		f := newFake()
		f.seed(idA, "team", map[string]any{"name": "old"})
		getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PUT" {
				apiErr(w, status, "no")
				return
			}
			f.ServeHTTP(w, r)
		})
		dir := t.TempDir()
		writeFile(t, dir, "b.yaml", wlYAML(idB, "new", 1024))
		code, out, errs := svmmctl(t, getenv, "apply", "-prune", "-manager", "team", "-f", dir)
		if code != want || f.wl[idA] == nil || !strings.Contains(out, idA+" old: orphan (not deleted") {
			t.Errorf("PUT %d: code=%d writes=%v out=%q err=%q", status, code, f.writes, out, errs)
		}
	}
}
