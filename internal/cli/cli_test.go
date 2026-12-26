package cli_test

import (
	"bytes"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/virtmm/svmmctl/internal/cli"
)

func env(t *testing.T, h http.HandlerFunc) func(string) string {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	vars := map[string]string{"SVMM_SERVER": srv.URL, "SVMM_TOKEN": "svmm_a_b", "SVMM_CA": ca}
	return func(k string) string { return vars[k] }
}

func run(t *testing.T, getenv func(string) string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := cli.Run(args, strings.NewReader(stdin), &out, &errb, getenv)
	return code, out.String(), errb.String()
}

func TestWhoamiTable(t *testing.T) {
	getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"user":{"via":"token","clusters":"all","role":"admin","username":"admin","token_id":"89"}}`)
	})
	code, out, _ := run(t, getenv, "", "whoami")
	if code != 0 || !strings.Contains(out, "admin") || !strings.Contains(out, "all") || !strings.HasPrefix(out, "USER") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	code, out, _ = run(t, getenv, "", "-o", "json", "whoami")
	if code != 0 || !strings.HasPrefix(out, `{"user"`) {
		t.Fatalf("json: code=%d out=%q", code, out)
	}
}

func TestApiSendsStdinAsTheBody(t *testing.T) {
	getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/api/v1/clusters" || string(b) != `{"name":"example"}` {
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(201)
		io.WriteString(w, `{"cluster":{"id":"c1"}}`)
	})
	code, out, errs := run(t, getenv, `{"name":"example"}`, "api", "post", "/clusters", "-d", "-")
	if code != 0 || strings.TrimSpace(out) != `{"cluster":{"id":"c1"}}` {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestServerErrorExitsOneWithTheMessage(t *testing.T) {
	getenv := env(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		io.WriteString(w, `{"error":{"code":"not_found","message":"Not found."}}`)
	})
	code, _, errs := run(t, getenv, "", "api", "GET", "/vms/a/b")
	if code != 1 || !strings.Contains(errs, "404 not_found: Not found.") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	getenv := func(string) string { return "" }
	for _, args := range [][]string{
		{}, {"nope"}, {"whoami", "x"}, {"api", "GET"}, {"api", "TRACE", "/me"},
		{"api", "GET", "../me"}, {"-o", "yaml", "whoami"},
	} {
		if code, _, _ := run(t, getenv, "", args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestConfigErrorsExitThree(t *testing.T) {
	for name, vars := range map[string]map[string]string{
		"no server":     {},
		"plain http":    {"SVMM_SERVER": "http://svmm.example", "SVMM_TOKEN": "t"},
		"no token":      {"SVMM_SERVER": "https://svmm.example"},
		"no token file": {"SVMM_SERVER": "https://svmm.example", "SVMM_TOKEN_FILE": "/nonexistent/token"},
	} {
		getenv := func(k string) string { return vars[k] }
		if code, _, errs := run(t, getenv, "", "whoami"); code != 3 || !strings.Contains(errs, "svmmctl:") {
			t.Errorf("%s: exit %d err=%q, want 3", name, code, errs)
		}
	}
}

// The usage text has one exit-status block, and it matches the constants.
func TestUsageHasOneExitStatusBlock(t *testing.T) {
	_, out, _ := run(t, func(string) string { return "" }, "", "help")
	if n := strings.Count(out, "exit status:"); n != 1 {
		t.Fatalf("%d exit status blocks", n)
	}
	if !strings.Contains(out, "5 refused") || strings.Contains(out, "3 refused") {
		t.Fatalf("exit codes do not match:\n%s", out)
	}
}
