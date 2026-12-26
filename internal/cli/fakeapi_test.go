package cli_test

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/virtmm/svmmctl/internal/fakeapi"
)

func TestApplyThenDiffAgainstTheFakeAPI(t *testing.T) {
	srv := httptest.NewTLSServer(fakeapi.New("demo-token"))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("demo-token\n"), 0o600)
	vars := map[string]string{"SVMM_SERVER": srv.URL, "SVMM_TOKEN_FILE": tok, "SVMM_CA": ca}
	getenv := func(k string) string { return vars[k] }

	// The demo file of the README.
	if code, out, errs := svmmctl(t, getenv, "apply", "-f", "../fakeapi/testdata"); code != 0 || !strings.Contains(out, "web: created") {
		t.Fatalf("apply: %d %q %q", code, out, errs)
	}
	if code, out, errs := svmmctl(t, getenv, "diff", "-f", "../fakeapi/testdata"); code != 0 || out != "" {
		t.Fatalf("diff after apply: %d %q %q", code, out, errs)
	}
	code, out, _ := svmmctl(t, getenv, "get", "workloads")
	if code != 0 || !strings.Contains(out, "running") || !strings.Contains(out, "lab-host-1") {
		t.Fatalf("get workloads: %d %q", code, out)
	}
	if code, out, _ := svmmctl(t, getenv, "whoami"); code != 0 || !strings.Contains(out, "fake") {
		t.Fatalf("whoami: %d %q", code, out)
	}
}

func TestFakeAPIRefusesIfMatchStar(t *testing.T) {
	srv := httptest.NewTLSServer(fakeapi.New("tok"))
	defer srv.Close()
	put := func(hdr, val string) int {
		req, _ := http.NewRequest("PUT", srv.URL+"/api/v1/workloads/"+idA, strings.NewReader(`{"spec":{"name":"web"},"managed_by":"m"}`))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(hdr, val)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := put("If-None-Match", "*"); c != 201 {
		t.Fatalf("create: %d", c)
	}
	if c := put("If-Match", "*"); c != 412 {
		t.Fatalf("If-Match: * must name a generation: %d", c)
	}
}

func TestFakeAPIDeleteHonoursIfMatch(t *testing.T) {
	srv := httptest.NewTLSServer(fakeapi.New("tok"))
	defer srv.Close()
	call := func(method, hdr, val string) int {
		var body io.Reader
		if method == "PUT" {
			body = strings.NewReader(`{"spec":{"name":"web"},"managed_by":"m"}`)
		}
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/workloads/"+idA, body)
		req.Header.Set("Authorization", "Bearer tok")
		if hdr != "" {
			req.Header.Set(hdr, val)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	call("PUT", "If-None-Match", "*")
	call("PUT", "If-Match", `"1"`)
	if c := call("DELETE", "If-Match", `"1"`); c != 412 {
		t.Fatalf("stale delete: %d", c)
	}
	if c := call("DELETE", "If-Match", `"2"`); c != 202 {
		t.Fatalf("delete: %d", c)
	}
}

// gitops prunes with If-Match, so a workload someone changed after the read is kept.
func TestPruneSendsTheGeneration(t *testing.T) {
	var got string
	inner := fakeapi.New("tok")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			got = r.Header.Get("If-Match")
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	getenv := func(k string) string {
		return map[string]string{"SVMM_SERVER": srv.URL, "SVMM_TOKEN": "tok", "SVMM_CA": ca}[k]
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "web.yaml"), []byte("id: "+idA+"\nname: web\nmemory_mib: 512\nvcpus: 1\n"), 0o600)
	// A second file stays: a prune of an empty desired state is refused.
	os.WriteFile(filepath.Join(dir, "db.yaml"), []byte("id: "+idB+"\nname: db\nmemory_mib: 512\nvcpus: 1\n"), 0o600)
	if code, _, errs := run(t, getenv, "", "apply", "-f", dir); code != 0 {
		t.Fatalf("apply: %d %s", code, errs)
	}
	os.Remove(filepath.Join(dir, "web.yaml"))
	if code, out, errs := run(t, getenv, "", "apply", "-prune", "-manager", "svmmctl", "-f", dir); code != 0 || !strings.Contains(out, "deleted") {
		t.Fatalf("prune: %d %q %s", code, out, errs)
	}
	if got != `"1"` {
		t.Fatalf("If-Match on the prune DELETE = %q", got)
	}
}
