package cli_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

type jsonRun struct {
	Results []struct{ ID, Name, Action, Reason string }
	Exit    int
}

// diff, apply and delete print one JSON object with -o json: the results and the exit status.
func TestJSONOutputOfDiffApplyDelete(t *testing.T) {
	getenv := psEnv(t)
	dir := t.TempDir()
	psFile(t, dir, "db.yaml")
	file := filepath.Join(dir, "db.yaml")
	step := func(wantExit int, wantAction string, args ...string) {
		t.Helper()
		code, out, errs := psRun(getenv, append([]string{"-o", "json"}, args...)...)
		var r jsonRun
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("%v: not one JSON object: %q (%v)", args, out, err)
		}
		if code != wantExit || r.Exit != wantExit || len(r.Results) != 1 || r.Results[0].Action != wantAction || r.Results[0].ID != psID {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errs)
		}
	}
	step(4, "create", "diff", "-f", dir)
	step(0, "created", "apply", "-f", dir)
	step(0, "unchanged", "apply", "-f", dir)
	step(5, "refused", "delete", "-manager", "other", "-f", file)
	step(0, "deleted", "delete", "-f", file)
}

// refusedJSON runs with -o json and checks for exit 5, one refused result and the reason on stderr.
func refusedJSON(t *testing.T, getenv func(string) string, reason string, args ...string) {
	t.Helper()
	code, out, errs := svmmctl(t, getenv, append([]string{"-o", "json"}, args...)...)
	var r jsonRun
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Errorf("%v: not one JSON object: %q (%v)", args, out, err)
		return
	}
	if code != 5 || r.Exit != 5 || len(r.Results) != 1 || r.Results[0].Action != "refused" ||
		!strings.Contains(r.Results[0].Reason, reason) || !strings.Contains(errs, reason) {
		t.Errorf("%v: code=%d out=%q err=%q", args, code, out, errs)
	}
}

// A refusal of the whole run, before any request, still prints the JSON object.
func TestJSONOutputOfARefusedRun(t *testing.T) {
	f := newFake()
	getenv := fakeEnv(t, f)
	bad := writeFile(t, t.TempDir(), "a.yaml", "id: [")
	repo := t.TempDir()
	writeFile(t, repo, "gitops.yaml", "repo_id: lab\n")
	inRepo := writeFile(t, repo, "a.yaml", wlYAML(idA, "web", 1024))
	for _, cmd := range []string{"diff", "apply", "delete"} {
		refusedJSON(t, getenv, "a.yaml", cmd, "-f", bad)
	}
	refusedJSON(t, getenv, "lab", "apply", "-f", repo)
	refusedJSON(t, getenv, "lab", "delete", "-f", inRepo)
	f.seed(idA, "team", map[string]any{"name": "web"})
	refusedJSON(t, getenv, "no workload files", "apply", "-prune", "-manager", "team", "-f", t.TempDir())
	if len(f.writes) != 0 {
		t.Errorf("writes: %v", f.writes)
	}
}

// With -o json the reason of a refused workload is on stderr too.
func TestJSONRefusalsAreOnStderr(t *testing.T) {
	f := newFake()
	f.seed(idA, "someone", map[string]any{"name": "web"})
	file := writeFile(t, t.TempDir(), "a.yaml", wlYAML(idA, "web", 1024))
	refusedJSON(t, fakeEnv(t, f), "managed by someone", "apply", "-f", file)
}

// 409, 412 and 422 on a DELETE are refusals (exit 5), as on a PUT; anything else is a failure.
func TestARefusedDeleteExitsFive(t *testing.T) {
	for status, want := range map[int]int{409: 5, 412: 5, 422: 5, 500: 1} {
		f := newFake()
		f.seed(idA, "team", map[string]any{"name": "old"})
		getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				apiErr(w, status, "no")
				return
			}
			f.ServeHTTP(w, r)
		})
		dir := t.TempDir()
		writeFile(t, dir, "b.yaml", wlYAML(idB, "db", 1024))
		for _, args := range [][]string{
			{"delete", "-manager", "team", "workload", idA},
			{"apply", "-prune", "-manager", "team", "-f", dir},
		} {
			code, out, errs := svmmctl(t, getenv, append([]string{"-o", "json"}, args...)...)
			if code != want || strings.Contains(out, `"refused"`) != (want == 5) || !strings.Contains(errs, "no from the fake") {
				t.Errorf("DELETE %d, %v: code=%d out=%q err=%q", status, args, code, out, errs)
			}
		}
	}
}
