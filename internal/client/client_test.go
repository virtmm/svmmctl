package client_test

import (
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/virtmm/svmmctl/internal/client"
)

// server starts a TLS test server and returns a config that trusts it.
func server(t *testing.T, h http.HandlerFunc) client.Config {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return client.Config{Server: srv.URL, Token: "svmm_id_secret", CAFile: ca}
}

func TestDoSendsTheTokenAndThePath(t *testing.T) {
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer svmm_id_secret" || r.URL.Path != "/api/v1/vms" || r.URL.RawQuery != "cluster=a" {
			http.Error(w, "bad request "+r.URL.String(), 400)
			return
		}
		io.WriteString(w, `{"vms":[]}`)
	})
	c, err := client.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Do("GET", "/vms?cluster=a", nil)
	if err != nil || string(out) != `{"vms":[]}` {
		t.Fatalf("out=%s err=%v", out, err)
	}
}

func TestServerErrorsKeepTheServersMessage(t *testing.T) {
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"error":{"code":"forbidden","message":"Your role does not allow this."}}`)
	})
	c, _ := client.New(cfg)
	_, err := c.Do("DELETE", "/vms/a/b", nil)
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 403 || apiErr.Code != "forbidden" ||
		!strings.Contains(err.Error(), "Your role does not allow this.") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var leaked bool
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
	}))
	defer other.Close()
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	c, _ := client.New(cfg)
	_, err := c.Do("GET", "/me", nil)
	if err == nil || leaked {
		t.Fatalf("redirect followed: err=%v leaked=%v", err, leaked)
	}
}

func TestNewRefusesUnsafeConfig(t *testing.T) {
	for _, cfg := range []client.Config{
		{Server: "", Token: "t"},
		{Server: "http://svmm:4000", Token: "t"},
		{Server: "https://user:pw@svmm:4443", Token: "t"},
		{Server: "https://svmm:4443"},
	} {
		if _, err := client.New(cfg); err == nil {
			t.Errorf("New(%+v) accepted", cfg)
		}
	}
}

func TestTokenFromFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "token")
	os.WriteFile(f, []byte("svmm_x_y\n"), 0o600)
	if _, err := client.New(client.Config{Server: "https://svmm:4443", TokenFile: f}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckPath(t *testing.T) {
	for p, ok := range map[string]bool{
		"/me": true, "/vms/a/b": true, "/commands?limit=5": true, "/vms/": true,
		"me": false, "//evil.example/x": false, "/vms/../tokens": false, "/./me": false,
		"https://evil.example/x": false, `/a\b`: false,
		"/vms/a%20b/u": true, "/vms/%2e%2e/tokens": false, "/vms/%2E%2E/tokens": false, "/vms/%zz": false,
	} {
		if err := client.CheckPath(p); (err == nil) != ok {
			t.Errorf("CheckPath(%q) = %v, want ok=%v", p, err, ok)
		}
	}
}

func TestBodyMustBeJSON(t *testing.T) {
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {})
	c, _ := client.New(cfg)
	if _, err := c.Do("POST", "/clusters", []byte("{not json")); err == nil {
		t.Fatal("invalid JSON body was sent")
	}
}

func TestEscapedSegmentsAreSentAsWritten(t *testing.T) {
	var got string
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.EscapedPath()
		io.WriteString(w, `{}`)
	})
	c, _ := client.New(cfg)
	// What a caller builds with url.PathEscape, and what a user types for svmmctl api.
	if _, err := c.Do("GET", "/vms/"+url.PathEscape("a b?c")+"/u", nil); err != nil {
		t.Fatal(err)
	}
	if got != "/api/v1/vms/a%20b%3Fc/u" {
		t.Errorf("path %q, want /api/v1/vms/a%%20b%%3Fc/u (escaped once)", got)
	}
}

func TestRefusedFieldsAreInTheError(t *testing.T) {
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		io.WriteString(w, `{"error":{"code":"invalid","message":"The request is not valid.","fields":{"state":"unknown state","name":["is required"]}}}`)
	})
	c, _ := client.New(cfg)
	_, err := c.Do("GET", "/vms?state=bogus", nil)
	want := "422 invalid: The request is not valid. (name is required; state unknown state)"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestConfigErrorsAreConfigErrors(t *testing.T) {
	_, err := client.New(client.Config{Server: "http://svmm.example", Token: "t"})
	var cfgErr *client.ConfigError
	if !errors.As(err, &cfgErr) {
		t.Fatalf("err = %v, want a ConfigError", err)
	}
}

func TestDoHeaderSendsHeadersButKeepsTheToken(t *testing.T) {
	cfg := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Match") != `"3"` || r.Header.Get("Authorization") != "Bearer svmm_id_secret" {
			http.Error(w, "bad headers", 400)
			return
		}
		io.WriteString(w, `{}`)
	})
	c, err := client.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{"If-Match": {`"3"`}, "authorization": {"Bearer other"}}
	if _, err := c.DoHeader("PUT", "/workloads/x", []byte(`{}`), h); err != nil {
		t.Fatal(err)
	}
}
