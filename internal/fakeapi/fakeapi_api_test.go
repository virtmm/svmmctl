package fakeapi_test

// Tests of internal/fakeapi: an in-memory Workloads API v1 for demos and tests.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/virtmm/svmmctl/internal/fakeapi"
)

const id = "7c9e6679-7425-40de-944b-e07fc1f90ae7"

func do(t *testing.T, srv *httptest.Server, method, path, token string, body any, hdr map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, srv.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m, resp.Header
}

func TestWorkloadsLifecycle(t *testing.T) {
	srv := httptest.NewTLSServer(fakeapi.New("tok"))
	defer srv.Close()
	spec := map[string]any{"name": "web", "power": "running", "placement": map[string]any{"pinned": "h1"}}

	if c, _, _ := do(t, srv, "GET", "/api/v1/workloads", "wrong", nil, nil); c != 401 {
		t.Fatalf("bad token: %d", c)
	}
	if c, _, _ := do(t, srv, "PUT", "/api/v1/workloads/"+id, "tok", map[string]any{"spec": spec, "managed_by": "m"}, nil); c != 428 {
		t.Fatalf("PUT without a precondition: %d", c)
	}
	c, m, _ := do(t, srv, "PUT", "/api/v1/workloads/"+id, "tok", map[string]any{"spec": spec, "managed_by": "m"}, map[string]string{"If-None-Match": "*"})
	if c != 201 || m["workload"].(map[string]any)["generation"] != float64(1) {
		t.Fatalf("create: %d %v", c, m)
	}
	c, m, h := do(t, srv, "GET", "/api/v1/workloads/"+id, "tok", nil, nil)
	w := m["workload"].(map[string]any)
	st := w["status"].(map[string]any)
	if c != 200 || h.Get("ETag") != `"1"` || st["phase"] != "running" || st["host_uuid"] != "h1" || w["spec"].(map[string]any)["name"] != "web" {
		t.Fatalf("get: %d %v %v", c, h, m)
	}
	if c, _, _ := do(t, srv, "PUT", "/api/v1/workloads/"+id, "tok", map[string]any{"spec": spec, "managed_by": "m"}, map[string]string{"If-None-Match": "*"}); c != 412 {
		t.Fatalf("create twice: %d", c)
	}
	if c, _, _ := do(t, srv, "PUT", "/api/v1/workloads/"+id, "tok", map[string]any{"spec": spec, "managed_by": "m"}, map[string]string{"If-Match": `"9"`}); c != 412 {
		t.Fatalf("stale generation: %d", c)
	}
	if c, _, _ := do(t, srv, "PUT", "/api/v1/workloads/"+id, "tok", map[string]any{"spec": spec, "managed_by": "other"}, map[string]string{"If-Match": `"1"`}); c != 409 {
		t.Fatalf("other manager: %d", c)
	}
	stopped := map[string]any{"name": "web", "power": "stopped"}
	c, m, _ = do(t, srv, "PUT", "/api/v1/workloads/"+id+"?force=true", "tok", map[string]any{"spec": stopped, "managed_by": "other"}, map[string]string{"If-Match": `"1"`})
	if c != 200 || m["workload"].(map[string]any)["managed_by"] != "other" {
		t.Fatalf("forced: %d %v", c, m)
	}
	_, m, _ = do(t, srv, "GET", "/api/v1/workloads?managed_by=other", "tok", nil, nil)
	if l := m["workloads"].([]any); len(l) != 1 || l[0].(map[string]any)["status"].(map[string]any)["phase"] != "stopped" {
		t.Fatalf("list: %v", m)
	}
	_, m, _ = do(t, srv, "GET", "/api/v1/workloads?managed_by=m", "tok", nil, nil)
	if l := m["workloads"].([]any); len(l) != 0 {
		t.Fatalf("filter: %v", m)
	}
	if c, _, _ := do(t, srv, "PUT", "/api/v1/workloads/NOT-A-UUID", "tok", map[string]any{"spec": spec, "managed_by": "m"}, map[string]string{"If-None-Match": "*"}); c != 422 {
		t.Fatalf("bad id: %d", c)
	}
	if c, _, _ := do(t, srv, "DELETE", "/api/v1/workloads/"+id, "tok", nil, nil); c != 202 {
		t.Fatalf("delete: %d", c)
	}
	if c, m, _ := do(t, srv, "GET", "/api/v1/workloads/"+id, "tok", nil, nil); c != 404 || m["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("after delete: %d %v", c, m)
	}
	if c, _, _ := do(t, srv, "GET", "/api/v1/me", "tok", nil, nil); c != 200 {
		t.Fatalf("/me: %d", c)
	}
}

// An If-Match from before a delete must not match the workload made again under the same id.
func TestTheGenerationSurvivesADelete(t *testing.T) {
	srv := httptest.NewTLSServer(fakeapi.New("tok"))
	defer srv.Close()
	path := "/api/v1/workloads/" + id
	body := map[string]any{"spec": map[string]any{"name": "web"}, "managed_by": "m"}
	create := map[string]string{"If-None-Match": "*"}
	old := map[string]string{"If-Match": `"1"`}
	do(t, srv, "PUT", path, "tok", body, create)
	if c, _, _ := do(t, srv, "DELETE", path, "tok", nil, old); c != 202 {
		t.Fatalf("delete: %d", c)
	}
	if c, _, h := do(t, srv, "PUT", path, "tok", body, create); c != 201 || h.Get("ETag") != `"2"` {
		t.Fatalf("create again: %d %v", c, h)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		if c, _, _ := do(t, srv, method, path, "tok", body, old); c != 412 {
			t.Fatalf("%s with the old generation: %d", method, c)
		}
	}
}
