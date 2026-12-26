// Package fakeapi is an in-memory SVMM Workloads API v1, for demos and tests. It keeps
// nothing on disk, and its reconciler is a pretend one: it never touches a VM.
package fakeapi

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var workloadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type status struct {
	Phase              string `json:"phase"`
	HostUUID           string `json:"host_uuid"`
	ObservedGeneration int    `json:"observed_generation"`
}

type workload struct {
	ID         string          `json:"id"`
	Spec       json.RawMessage `json:"spec"`
	ManagedBy  string          `json:"managed_by"`
	Generation int             `json:"generation"`
	Status     status          `json:"status"`
}

type server struct {
	token string
	mu    sync.Mutex
	wl    map[string]*workload
	gens  map[string]int // the last generation of a deleted id: an old If-Match must never match again
}

// New returns the API handler. Every request must carry Authorization: Bearer token;
// an empty token lets nobody in.
func New(token string) http.Handler {
	s := &server{token: token, wl: map[string]*workload{}, gens: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/me", s.me)
	mux.HandleFunc("GET /api/v1/workloads", s.list)
	mux.HandleFunc("GET /api/v1/workloads/{id}", s.get)
	mux.HandleFunc("PUT /api/v1/workloads/{id}", s.put)
	mux.HandleFunc("DELETE /api/v1/workloads/{id}", s.delete)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		apiError(w, http.StatusNotFound, "not_found", "no such route", nil)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "Bearer " + s.token
		if s.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
			apiError(w, http.StatusUnauthorized, "unauthorized", "a valid bearer token is required", nil)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, code int, errCode, msg string, fields map[string]string) {
	e := map[string]any{"code": errCode, "message": msg}
	if fields != nil {
		e["fields"] = fields
	}
	writeJSON(w, code, map[string]any{"error": e})
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": map[string]any{
		"username": "fake", "role": "admin", "clusters": "all", "via": "token",
	}})
}

func (s *server) list(w http.ResponseWriter, r *http.Request) {
	managedBy, filter := r.URL.Query()["managed_by"]
	s.mu.Lock()
	out := []workload{}
	for _, wl := range s.wl {
		if !filter || slices.Contains(managedBy, wl.ManagedBy) {
			out = append(out, *wl)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b workload) int { return strings.Compare(a.ID, b.ID) })
	writeJSON(w, http.StatusOK, map[string]any{"workloads": out})
}

func (s *server) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	wl, ok := s.wl[r.PathValue("id")]
	var cp workload
	if ok {
		cp = *wl
	}
	s.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "not_found", "no such workload", nil)
		return
	}
	w.Header().Set("ETag", strconv.Quote(strconv.Itoa(cp.Generation)))
	writeJSON(w, http.StatusOK, map[string]any{"workload": cp})
}

func (s *server) delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	cur, ok := s.wl[id]
	stale := false
	if ok {
		if m := r.Header.Get("If-Match"); m != "" {
			g, valid := generation(m)
			stale = !valid || g != cur.Generation
		}
		if !stale {
			s.gens[id] = cur.Generation
			delete(s.wl, id)
		}
	}
	s.mu.Unlock()
	switch {
	case !ok:
		apiError(w, http.StatusNotFound, "not_found", "no such workload", nil)
	case stale:
		apiError(w, http.StatusPreconditionFailed, "generation_mismatch", "the workload changed since it was read", nil)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"id": id})
	}
}

// reconcile is the pretend reconciler: it decides the status from the spec at once.
func reconcile(spec json.RawMessage, generation int) status {
	var sp struct {
		Power     any `json:"power"`
		Placement any `json:"placement"`
	}
	json.Unmarshal(spec, &sp)
	st := status{Phase: "running", HostUUID: "fake-host", ObservedGeneration: generation}
	if sp.Power == "stopped" {
		st.Phase = "stopped"
	}
	if p, ok := sp.Placement.(map[string]any); ok {
		if h, ok := p["pinned"].(string); ok && h != "" {
			st.HostUUID = h
		}
	}
	return st
}

// generation reads an If-Match value such as "3" or W/"3"; ok is false when it is not one.
func generation(v string) (int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "W/")
	u, err := strconv.Unquote(v)
	if err != nil {
		u = v
	}
	n, err := strconv.Atoi(u)
	return n, err == nil
}

func (s *server) put(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !workloadID.MatchString(id) {
		apiError(w, http.StatusUnprocessableEntity, "invalid", "the id must be a lower-case uuid", map[string]string{"id": "is not a lower-case uuid"})
		return
	}
	var body struct {
		Spec      json.RawMessage `json:"spec"`
		ManagedBy string          `json:"managed_by"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		apiError(w, http.StatusUnprocessableEntity, "invalid", "the body is not a workload: "+err.Error(), nil)
		return
	}
	var specObj map[string]any
	if len(body.Spec) == 0 || json.Unmarshal(body.Spec, &specObj) != nil || specObj == nil {
		apiError(w, http.StatusUnprocessableEntity, "invalid", "the body needs a spec object", map[string]string{"spec": "is required and must be an object"})
		return
	}
	ifNone, ifMatch := r.Header.Get("If-None-Match"), r.Header.Get("If-Match")
	if ifNone == "" && ifMatch == "" {
		apiError(w, http.StatusPreconditionRequired, "precondition_required", "send If-None-Match: * to create or If-Match: \"<generation>\" to replace", nil)
		return
	}
	force := r.URL.Query().Get("force") == "true"

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, exists := s.wl[id]
	code := http.StatusOK
	switch {
	case ifNone != "":
		if strings.TrimSpace(ifNone) != "*" {
			apiError(w, http.StatusUnprocessableEntity, "invalid", "If-None-Match takes only *", nil)
			return
		}
		if exists {
			apiError(w, http.StatusPreconditionFailed, "generation_mismatch", "the workload exists already", nil)
			return
		}
		cur = &workload{ID: id, Generation: s.gens[id]}
		code = http.StatusCreated
	default:
		if !exists {
			apiError(w, http.StatusPreconditionFailed, "generation_mismatch", "there is no workload to replace", nil)
			return
		}
		if g, ok := generation(ifMatch); !ok || g != cur.Generation {
			apiError(w, http.StatusPreconditionFailed, "generation_mismatch", "the workload is at generation "+strconv.Itoa(cur.Generation), nil)
			return
		}
		if body.ManagedBy != cur.ManagedBy && !force {
			apiError(w, http.StatusConflict, "managed_elsewhere", "the workload is managed by "+strconv.Quote(cur.ManagedBy)+"; force=true takes it over", nil)
			return
		}
	}
	next := *cur
	next.Spec = body.Spec
	next.ManagedBy = body.ManagedBy
	next.Generation++
	next.Status = reconcile(next.Spec, next.Generation)
	s.wl[id] = &next
	w.Header().Set("ETag", strconv.Quote(strconv.Itoa(next.Generation)))
	writeJSON(w, code, map[string]any{"workload": next})
}
