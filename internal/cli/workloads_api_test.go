package cli_test

// Tests of svmmctl get/diff/apply/delete against the Workloads API v1 (SVMM §23.10).
// The fake server below is the tests' model of the server: tests may not depend on anything else.

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/virtmm/svmmctl/internal/cli"
)

type fakeWorkload struct {
	ID         string         `json:"id"`
	Spec       map[string]any `json:"spec"`
	ManagedBy  string         `json:"managed_by"`
	Generation int            `json:"generation"`
	Status     map[string]any `json:"status"`
}

type fakeServer struct {
	mu      sync.Mutex
	wl      map[string]*fakeWorkload
	writes  []string // "PUT id <if-match> <if-none-match> <force>" and "DELETE id"
	failAll bool
}

func newFake() *fakeServer { return &fakeServer{wl: map[string]*fakeWorkload{}} }

func (f *fakeServer) seed(id, managedBy string, spec map[string]any) {
	f.wl[id] = &fakeWorkload{ID: id, Spec: spec, ManagedBy: managedBy, Generation: 1,
		Status: map[string]any{"phase": "running", "host_uuid": "h1"}}
}

func apiErr(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"code":%q,"message":"%s from the fake"}}`, code, code)
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAll {
		apiErr(w, 500, "internal")
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/workloads")
	if !ok {
		apiErr(w, 404, "not_found")
		return
	}
	id := strings.TrimPrefix(rest, "/")
	switch {
	case r.Method == "GET" && id == "":
		list := []*fakeWorkload{}
		for _, v := range f.wl {
			if mb := r.URL.Query().Get("managed_by"); mb == "" || mb == v.ManagedBy {
				list = append(list, v)
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"workloads": list})
	case r.Method == "GET":
		v := f.wl[id]
		if v == nil {
			apiErr(w, 404, "not_found")
			return
		}
		w.Header().Set("ETag", strconv.Quote(strconv.Itoa(v.Generation)))
		json.NewEncoder(w).Encode(map[string]any{"workload": v})
	case r.Method == "PUT":
		var body struct {
			Spec      map[string]any `json:"spec"`
			ManagedBy string         `json:"managed_by"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Spec == nil {
			apiErr(w, 422, "invalid")
			return
		}
		im, inm, force := r.Header.Get("If-Match"), r.Header.Get("If-None-Match"), r.URL.Query().Get("force")
		f.writes = append(f.writes, fmt.Sprintf("PUT %s %s %s %s", id, im, inm, force))
		v := f.wl[id]
		switch {
		case im == "" && inm == "":
			apiErr(w, 428, "precondition_required")
		case inm == "*" && v != nil, im != "" && (v == nil || im != strconv.Quote(strconv.Itoa(v.Generation))):
			apiErr(w, 412, "generation_mismatch")
		case v != nil && v.ManagedBy != body.ManagedBy && force != "true":
			apiErr(w, 409, "managed_elsewhere")
		default:
			if v == nil {
				v = &fakeWorkload{ID: id, Status: map[string]any{"phase": "pending"}}
				f.wl[id] = v
				w.WriteHeader(201)
			}
			v.Spec, v.ManagedBy = body.Spec, body.ManagedBy
			v.Generation++
			json.NewEncoder(w).Encode(map[string]any{"workload": v})
		}
	case r.Method == "DELETE":
		f.writes = append(f.writes, "DELETE "+id)
		if f.wl[id] == nil {
			apiErr(w, 404, "not_found")
			return
		}
		delete(f.wl, id)
		w.WriteHeader(202)
		io.WriteString(w, `{}`)
	default:
		apiErr(w, 405, "method_not_allowed")
	}
}

func fakeEnv(t *testing.T, f *fakeServer) func(string) string {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	vars := map[string]string{"SVMM_SERVER": srv.URL, "SVMM_TOKEN": "svmm_a_b", "SVMM_CA": ca}
	return func(k string) string { return vars[k] }
}

func svmmctl(t *testing.T, getenv func(string) string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := cli.Run(args, strings.NewReader(""), &out, &errb, getenv)
	return code, out.String(), errb.String()
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	idA = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	idB = "0b3f1c2e-1111-4222-8333-944455556666"
	idC = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
)

func wlYAML(id, name string, mem int) string {
	return fmt.Sprintf(`id: %s
name: %s
memory_mib: %d
vcpus: 2
disk_kind: new_qcow2
disk_size_gib: 10
source_kind: none
network: default
placement:
  pinned: h1
lifecycle: libvirt-autostart
power: running
cloud_init:
  user_data: |
    #cloud-config
    hostname: %s
`, id, name, mem, name)
}

func TestApplyCreatesEveryWorkloadInADirectory(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, dir, "sub/b.yml", wlYAML(idB, "db", 2048))
	writeFile(t, dir, "README.md", "not a workload")

	code, out, errs := svmmctl(t, env, "apply", "-f", dir)
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	if len(f.wl) != 2 || f.wl[idA] == nil || f.wl[idB] == nil {
		t.Fatalf("store: %v", f.wl)
	}
	a := f.wl[idA]
	if a.ManagedBy != "svmmctl" || a.Spec["name"] != "web" || a.Spec["memory_mib"] != float64(1024) {
		t.Fatalf("workload a: %+v", a)
	}
	if _, has := a.Spec["id"]; has {
		t.Fatalf("id must not be inside spec: %v", a.Spec)
	}
	if pl, _ := a.Spec["placement"].(map[string]any); pl["pinned"] != "h1" {
		t.Fatalf("placement: %v", a.Spec["placement"])
	}
	for _, w := range f.writes {
		if !strings.HasSuffix(w, " *  ") && !strings.Contains(w, "  * ") {
			t.Fatalf("a create must send If-None-Match: * and no If-Match: %q", w)
		}
	}
	if !strings.Contains(out, "web") || !strings.Contains(out, "created") {
		t.Fatalf("output should name what was created: %q", out)
	}
}

func TestApplyUpdatesOnlyWhatChanged(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	writeFile(t, dir, "b.yaml", wlYAML(idB, "db", 2048))
	if code, _, errs := svmmctl(t, env, "apply", "-f", dir); code != 0 {
		t.Fatalf("first apply: %s", errs)
	}
	f.writes = nil

	code, out, _ := svmmctl(t, env, "apply", "-f", dir)
	if code != 0 || len(f.writes) != 0 || !strings.Contains(out, "unchanged") {
		t.Fatalf("second apply must send nothing: code=%d writes=%v out=%q", code, f.writes, out)
	}

	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 4096))
	code, out, errs := svmmctl(t, env, "apply", "-f", dir)
	if code != 0 || len(f.writes) != 1 || f.writes[0] != `PUT `+idA+` "1"  ` {
		t.Fatalf("update: code=%d writes=%q out=%q err=%q", code, f.writes, out, errs)
	}
	if f.wl[idA].Spec["memory_mib"] != float64(4096) || f.wl[idA].Generation != 2 {
		t.Fatalf("store: %+v", f.wl[idA])
	}
	if !strings.Contains(out, "updated") {
		t.Fatalf("output: %q", out)
	}
}

func TestDiffChangesNothingAndExitsFourWhenApplyWould(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idB, "svmmctl", map[string]any{"name": "db"})

	code, out, _ := svmmctl(t, env, "diff", "-f", dir)
	if code != 4 || len(f.writes) != 0 {
		t.Fatalf("code=%d writes=%v", code, f.writes)
	}
	if !strings.Contains(out, "create") || !strings.Contains(out, idA) {
		t.Fatalf("diff must list the create: %q", out)
	}
	if !strings.Contains(out, "orphan") || !strings.Contains(out, idB) {
		t.Fatalf("diff must list a workload of this manager with no file: %q", out)
	}

	if code, _, errs := svmmctl(t, env, "apply", "-f", dir); code != 0 {
		t.Fatalf("apply: %s", errs)
	}
	delete(f.wl, idB)
	if code, out, _ := svmmctl(t, env, "diff", "-f", dir); code != 0 {
		t.Fatalf("nothing to change: code=%d out=%q", code, out)
	}

	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 512))
	code, out, _ = svmmctl(t, env, "diff", "-f", dir)
	if code != 4 || !strings.Contains(out, "memory_mib") {
		t.Fatalf("an update names the changed field: code=%d out=%q", code, out)
	}
}

func TestPruneDeletesOnlyThisManagersOrphans(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idB, "svmmctl", map[string]any{"name": "old"})
	f.seed(idC, "gitops:other", map[string]any{"name": "theirs"})

	code, out, _ := svmmctl(t, env, "apply", "-f", dir)
	if code != 0 || f.wl[idB] == nil || !strings.Contains(out, "orphan") {
		t.Fatalf("without -prune an orphan is only reported: code=%d out=%q", code, out)
	}

	code, out, errs := svmmctl(t, env, "apply", "-prune", "-manager", "svmmctl", "-f", dir)
	if code != 0 || f.wl[idB] != nil || f.wl[idC] == nil {
		t.Fatalf("prune: code=%d store=%v out=%q err=%q", code, f.wl, out, errs)
	}
	for _, w := range f.writes {
		if strings.Contains(w, idC) {
			t.Fatalf("another manager's workload was touched: %q", w)
		}
	}
}

func TestAnotherManagersWorkloadIsRefusedUnlessForced(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idA, "gitops:other", map[string]any{"name": "web", "memory_mib": 1})

	code, out, errs := svmmctl(t, env, "apply", "-f", dir)
	if code != 5 || len(f.writes) != 0 || !strings.Contains(out+errs, "gitops:other") {
		t.Fatalf("code=%d writes=%v out=%q err=%q", code, f.writes, out, errs)
	}

	code, _, errs = svmmctl(t, env, "apply", "-force", "-f", dir)
	if code != 0 || f.wl[idA].ManagedBy != "svmmctl" || len(f.writes) != 1 || !strings.HasSuffix(f.writes[0], " true") {
		t.Fatalf("forced: code=%d writes=%q err=%q", code, f.writes, errs)
	}
}

func TestInvalidFilesStopTheWholeRunBeforeAnyRequest(t *testing.T) {
	cases := map[string]string{
		"unknown key":   wlYAML(idA, "web", 1024) + "memory: 4G\n",
		"upper id":      wlYAML(strings.ToUpper(idA), "web", 1024),
		"no id":         strings.Replace(wlYAML(idA, "web", 1024), "id: "+idA+"\n", "", 1),
		"no name":       strings.Replace(wlYAML(idA, "web", 1024), "name: web\n", "", 1),
		"bad yaml":      "id: [",
		"bad lifecycle": strings.Replace(wlYAML(idA, "web", 1024), "libvirt-autostart", "forever", 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			env := fakeEnv(t, f)
			dir := t.TempDir()
			writeFile(t, dir, "good.yaml", wlYAML(idB, "db", 1024))
			bad := writeFile(t, dir, "bad.yaml", body)
			code, out, errs := svmmctl(t, env, "apply", "-f", dir)
			if code != 5 || len(f.writes) != 0 || len(f.wl) != 0 {
				t.Fatalf("code=%d writes=%v out=%q err=%q", code, f.writes, out, errs)
			}
			if !strings.Contains(errs, filepath.Base(bad)) {
				t.Fatalf("the error must name the file: %q", errs)
			}
		})
	}

	t.Run("duplicate id", func(t *testing.T) {
		f := newFake()
		env := fakeEnv(t, f)
		dir := t.TempDir()
		writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
		writeFile(t, dir, "b.yaml", wlYAML(idA, "web2", 1024))
		if code, _, errs := svmmctl(t, env, "apply", "-f", dir); code != 5 || len(f.writes) != 0 || !strings.Contains(errs, idA) {
			t.Fatalf("code=%d err=%q", code, errs)
		}
	})
}

func TestGitopsDirectoryIsNotForPeople(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "gitops.yaml", "repo_id: lab\n")
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idB, "gitops:lab", map[string]any{"name": "gone"})

	code, out, errs := svmmctl(t, env, "apply", "-f", dir)
	if code != 5 || len(f.writes) != 0 || !strings.Contains(out+errs, "diff") {
		t.Fatalf("apply on a gitops repo: code=%d out=%q err=%q", code, out, errs)
	}
	// diff works there, as manager gitops:<repo_id>.
	code, out, _ = svmmctl(t, env, "diff", "-f", dir)
	if code != 4 || !strings.Contains(out, idB) || !strings.Contains(out, "orphan") {
		t.Fatalf("diff on a gitops repo: code=%d out=%q", code, out)
	}
}

func TestServerErrorsExitOne(t *testing.T) {
	f := newFake()
	f.failAll = true
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	if code, _, _ := svmmctl(t, env, "apply", "-f", dir); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if code, _, _ := svmmctl(t, env, "diff", "-f", dir); code != 1 {
		t.Fatalf("diff code=%d", code)
	}
}

func TestApplySendsTheGenerationItRead(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	dir := t.TempDir()
	writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	f.seed(idA, "svmmctl", map[string]any{"name": "web"})
	f.wl[idA].Generation = 7
	// A writer that read generation 7 and a server that moved on: the fake answers 412 to a wrong If-Match.
	code, _, errs := svmmctl(t, env, "apply", "-f", dir)
	if code != 0 || len(f.writes) != 1 || !strings.Contains(f.writes[0], `"7"`) {
		t.Fatalf("apply must send the generation it read: code=%d writes=%q err=%q", code, f.writes, errs)
	}
}

func TestGetAndDelete(t *testing.T) {
	f := newFake()
	env := fakeEnv(t, f)
	f.seed(idA, "svmmctl", map[string]any{"name": "web", "lifecycle": "cluster"})

	code, out, _ := svmmctl(t, env, "get", "workloads")
	if code != 0 || !strings.HasPrefix(out, "ID") || !strings.Contains(out, idA) || !strings.Contains(out, "running") || !strings.Contains(out, "web") {
		t.Fatalf("get workloads: code=%d out=%q", code, out)
	}
	code, out, _ = svmmctl(t, env, "-o", "json", "get", "workload", idA)
	if code != 0 || !strings.Contains(out, `"generation"`) {
		t.Fatalf("get workload: code=%d out=%q", code, out)
	}
	if code, _, _ := svmmctl(t, env, "get", "workload", "nope"); code != 1 {
		t.Fatalf("unknown workload: code=%d", code)
	}

	dir := t.TempDir()
	file := writeFile(t, dir, "a.yaml", wlYAML(idA, "web", 1024))
	code, _, errs := svmmctl(t, env, "delete", "-f", file)
	if code != 0 || f.wl[idA] != nil {
		t.Fatalf("delete -f: code=%d err=%q", code, errs)
	}
	f.seed(idB, "svmmctl", map[string]any{"name": "db"})
	if code, _, _ := svmmctl(t, env, "delete", "workload", idB); code != 0 || f.wl[idB] != nil {
		t.Fatalf("delete workload: code=%d", code)
	}
}
