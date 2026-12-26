package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/virtmm/svmmctl/internal/client"
)

// exitError carries an exit status. Its message, when there is one, is printed by Run.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// asExit gives the exit status of any error: an error that names none is a failure.
func asExit(err error) *exitError {
	var exit *exitError
	switch {
	case err == nil:
		return &exitError{code: exitOK}
	case errors.As(err, &exit):
		return exit
	}
	return &exitError{code: exitFailed, msg: err.Error()}
}

// verdict says how a write the server did not accept ends: refused (exit 5) or failed (exit 1).
func verdict(err error) (action string, code int) {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && slices.Contains([]int{409, 412, 422}, apiErr.Status) {
		return "refused", exitRefused
	}
	return "failed", exitFailed
}

// worse keeps the status that wins: 1, then 5 (refused), then 4 (changes), then 0.
func worse(a, b int) int {
	rank := map[int]int{exitFailed: 4, exitRefused: 3, exitChanges: 2, exitOK: 0}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

type workload struct {
	ID         string         `json:"id"`
	Spec       map[string]any `json:"spec"`
	ManagedBy  string         `json:"managed_by"`
	Generation int            `json:"generation"`
	Status     struct {
		Phase    string `json:"phase"`
		HostUUID string `json:"host_uuid"`
	} `json:"status"`
}

func (w *workload) name() string {
	s, _ := w.Spec["name"].(string)
	return dash(s)
}

func workloadPath(id string) string { return "/workloads/" + url.PathEscape(id) }

func listWorkloads(c *client.Client, managedBy string) ([]byte, []workload, error) {
	p := "/workloads"
	if managedBy != "" {
		p += "?managed_by=" + url.QueryEscape(managedBy)
	}
	out, err := c.Do("GET", p, nil)
	if err != nil {
		return out, nil, err
	}
	var r struct {
		Workloads []workload `json:"workloads"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return out, nil, fmt.Errorf("unexpected answer from /workloads: %w", err)
	}
	return out, r.Workloads, nil
}

// getWorkload returns the stored workload, or nil when there is none.
func getWorkload(c *client.Client, id string) (*workload, error) {
	out, err := c.Do("GET", workloadPath(id), nil)
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r struct {
		Workload workload `json:"workload"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("unexpected answer from /workloads/%s: %w", id, err)
	}
	return &r.Workload, nil
}

// outWriter keeps the first write error, so a command that prints many lines can still end in
// exit 1 when its output was lost.
type outWriter struct {
	w   io.Writer
	err error
}

func (o *outWriter) Write(b []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	n, err := o.w.Write(b)
	if err != nil {
		o.err = err
	}
	return n, err
}

// withOutput runs f with stdout wrapped and turns a lost write into exit 1.
func withOutput(stdout io.Writer, f func(io.Writer) error) error {
	o := &outWriter{w: stdout}
	err := f(o)
	if o.err == nil {
		return err
	}
	code := exitFailed
	var exit *exitError
	if errors.As(err, &exit) && exit.msg != "" {
		return &exitError{code: code, msg: exit.msg + "; writing output: " + o.err.Error()}
	}
	return &exitError{code: code, msg: "writing output: " + o.err.Error()}
}

// result is one line of diff, apply or delete output, as -o json prints it.
type result struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
}

// sink prints the lines of diff, apply and delete: as text, or with asJSON collected into one
// {"results": [...], "exit": N} object by finish.
type sink struct {
	w      io.Writer
	asJSON bool
	list   []result
}

// line reports one outcome. Text: "ID NAME: action", "action (reason)" or, for a refusal, "refused: reason".
func (s *sink) line(id, name, action, reason string) error {
	if s.asJSON {
		s.list = append(s.list, result{id, name, action, reason})
		return nil
	}
	text := action
	switch {
	case reason == "":
	case action == "refused":
		text += ": " + reason
	default:
		text += " (" + reason + ")"
	}
	_, err := fmt.Fprintf(s.w, "%s %s: %s\n", id, name, text)
	return err
}

// problem records a failure that is already on stderr: only -o json keeps it.
func (s *sink) problem(id, name, action, reason string) {
	if s.asJSON {
		s.list = append(s.list, result{id, name, action, reason})
	}
}

// finish prints the JSON object with the exit status err will give; text output has nothing to add.
// An err with a message is about the whole run: it becomes a result without id and name.
func (s *sink) finish(err error) error {
	if !s.asJSON {
		return err
	}
	exit := asExit(err)
	if exit.msg != "" {
		action := "failed"
		if exit.code == exitRefused {
			action = "refused"
		}
		s.problem("", "", action, exit.msg)
	}
	if s.list == nil {
		s.list = []result{}
	}
	b, _ := json.Marshal(map[string]any{"results": s.list, "exit": exit.code})
	if _, werr := fmt.Fprintf(s.w, "%s\n", b); werr != nil {
		return werr
	}
	return err
}

func workloadsTable(c *client.Client, stdout io.Writer, output string) error {
	out, list, err := listWorkloads(c, "")
	if err != nil || output == "json" {
		return write(stdout, out, err)
	}
	return withOutput(stdout, func(stdout io.Writer) error { return workloadsRows(stdout, list) })
}

func workloadsRows(stdout io.Writer, list []workload) error {
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tPHASE\tHOST\tLIFECYCLE\tMANAGED_BY")
	for _, w := range list {
		lifecycle, _ := w.Spec["lifecycle"].(string)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", w.ID, w.name(), dash(w.Status.Phase), dash(w.Status.HostUUID), dash(lifecycle), dash(w.ManagedBy))
	}
	return tw.Flush()
}

func workloadShow(c *client.Client, stdout io.Writer, id string) error {
	out, err := c.Do("GET", workloadPath(id), nil)
	return write(stdout, out, err)
}

// deleteChecked reads each workload first and deletes it only when manager manages it, or with
// force. The DELETE carries the generation read, so a workload taken over meanwhile stays.
func deleteChecked(c *client.Client, out *sink, stderr io.Writer, ids []string, names map[string]string, manager string, force bool) error {
	code := 0
	for _, id := range ids {
		cur, err := getWorkload(c, id)
		if err != nil {
			fmt.Fprintf(stderr, "svmmctl: %s %s: %v\n", id, dash(names[id]), err)
			out.problem(id, dash(names[id]), "failed", err.Error())
			code = worse(code, exitFailed)
			continue
		}
		if cur == nil {
			// Without a generation to match, a DELETE could remove a workload made since the read.
			fmt.Fprintf(stderr, "svmmctl: %s %s: no such workload\n", id, dash(names[id]))
			out.problem(id, dash(names[id]), "failed", "no such workload")
			code = worse(code, exitFailed)
			continue
		}
		if names[id] == "" {
			names[id] = cur.name()
		}
		if cur.ManagedBy != manager && !force {
			fmt.Fprintf(stderr, "svmmctl: %s %s: refused: managed by %s, not %s (-manager %s or -force deletes it)\n",
				id, dash(names[id]), dash(cur.ManagedBy), manager, dash(cur.ManagedBy))
			out.problem(id, dash(names[id]), "refused", "managed by "+dash(cur.ManagedBy)+", not "+manager)
			code = worse(code, exitRefused)
			continue
		}
		if err := deleteWorkloads(c, out, stderr, []string{id}, names, map[string]int{id: cur.Generation}); err != nil {
			code = worse(code, asExit(err).code)
		}
	}
	if code != 0 {
		return &exitError{code: code}
	}
	return nil
}

// deleteWorkloads deletes by id. The DELETE carries the generation in gens as If-Match, so a
// workload changed or taken over since it was read is not removed (412).
func deleteWorkloads(c *client.Client, out *sink, stderr io.Writer, ids []string, names map[string]string, gens map[string]int) error {
	code := 0
	for _, id := range ids {
		header := http.Header{"If-Match": {strconv.Quote(strconv.Itoa(gens[id]))}}
		if _, err := c.DoHeader("DELETE", workloadPath(id), nil, header); err != nil {
			action, c := verdict(err)
			fmt.Fprintf(stderr, "svmmctl: %s %s: %v\n", id, dash(names[id]), err)
			out.problem(id, dash(names[id]), action, err.Error())
			code = worse(code, c)
			continue
		}
		if err := out.line(id, dash(names[id]), "deleted", ""); err != nil {
			return err
		}
	}
	if code != 0 {
		return &exitError{code: code}
	}
	return nil
}

type reconcileOpts struct {
	manager string
	diff    bool // report only: no PUT, no DELETE
	prune   bool
	orphans bool // the files are the whole desired state: look for workloads without one
	force   bool
}

// reconcile makes the server's workloads of opts.manager match files, or with opts.diff only says how it would.
func reconcile(c *client.Client, stdout, stderr io.Writer, asJSON bool, files []workloadFile, opts reconcileOpts) error {
	return withOutput(stdout, func(stdout io.Writer) error {
		out := &sink{w: stdout, asJSON: asJSON}
		return out.finish(reconcileAll(c, out, stderr, files, opts))
	})
}

func reconcileAll(c *client.Client, out *sink, stderr io.Writer, files []workloadFile, opts reconcileOpts) error {
	// No files at all is far more often a wrong path or a broken commit than a wish to
	// delete everything, and a prune deletes disks too.
	if opts.prune && !opts.diff && len(files) == 0 {
		return &exitError{code: exitRefused, msg: "no workload files in the desired state: refusing to prune the workloads of " + opts.manager}
	}
	var mine []workload
	if opts.orphans {
		var err error
		if _, mine, err = listWorkloads(c, opts.manager); err != nil {
			return err
		}
	}
	code := 0
	for _, f := range files {
		code = worse(code, reconcileOne(c, out, stderr, f, opts))
	}
	allApplied := code == 0
	inFiles := map[string]bool{}
	for _, f := range files {
		inFiles[f.ID] = true
	}
	for _, w := range mine {
		if inFiles[w.ID] || w.ManagedBy != opts.manager {
			continue
		}
		switch {
		case opts.diff:
			out.line(w.ID, w.name(), "orphan", "")
			code = worse(code, exitChanges)
		case opts.prune && !allApplied:
			// The files may replace this workload with one that was not made.
			out.line(w.ID, w.name(), "orphan", "not deleted: not every file was applied")
		case opts.prune:
			if err := deleteWorkloads(c, out, stderr, []string{w.ID}, map[string]string{w.ID: w.name()}, map[string]int{w.ID: w.Generation}); err != nil {
				code = worse(code, asExit(err).code)
			}
		default:
			out.line(w.ID, w.name(), "orphan", "apply -prune deletes it")
		}
	}
	if code != 0 {
		return &exitError{code: code}
	}
	return nil
}

// reconcileOne handles one file and returns its exit status.
func reconcileOne(c *client.Client, out *sink, stderr io.Writer, f workloadFile, opts reconcileOpts) int {
	line := func(action, reason string) { out.line(f.ID, f.Name, action, reason) }
	fail := func(err error) int {
		fmt.Fprintf(stderr, "svmmctl: %s %s: %v\n", f.ID, f.Name, err)
		out.problem(f.ID, f.Name, "failed", err.Error())
		return 1
	}
	refuse := func(reason string) int {
		if out.asJSON { // text output has the reason in its line
			fmt.Fprintf(stderr, "svmmctl: %s %s: refused: %s\n", f.ID, f.Name, reason)
		}
		line("refused", reason)
		return exitRefused
	}
	cur, err := getWorkload(c, f.ID)
	if err != nil {
		return fail(err)
	}
	header := http.Header{}
	p := workloadPath(f.ID)
	var keys []string
	switch {
	case cur == nil:
		if opts.diff {
			line("create", "")
			return exitChanges
		}
		header.Set("If-None-Match", "*")
	case cur.ManagedBy != opts.manager && !opts.force:
		return refuse("managed by " + dash(cur.ManagedBy) + " (-force takes it over)")
	default:
		keys = changedKeys(cur.Spec, f.Spec)
		if cur.ManagedBy != opts.manager {
			keys = append(keys, "managed_by")
			p += "?force=true"
		}
		if len(keys) == 0 {
			if !opts.diff {
				line("unchanged", "")
			}
			return 0
		}
		if opts.diff {
			line("update", strings.Join(keys, ", "))
			return exitChanges
		}
		header.Set("If-Match", strconv.Quote(strconv.Itoa(cur.Generation)))
	}
	body, err := json.Marshal(map[string]any{"spec": f.Spec, "managed_by": opts.manager})
	if err != nil {
		return fail(err)
	}
	if _, err := c.DoHeader("PUT", p, body, header); err != nil {
		if _, code := verdict(err); code == exitRefused {
			return refuse(err.Error())
		}
		return fail(err)
	}
	if cur == nil {
		line("created", "")
	} else {
		line("updated", strings.Join(keys, ", "))
	}
	return 0
}

// changedKeys lists the top-level keys whose values differ, compared as JSON values.
func changedKeys(have, want map[string]any) []string {
	var keys []string
	for k, v := range want {
		// A key with null is not the same as no key: the server keeps the spec as sent.
		if old, ok := have[k]; !ok || !reflect.DeepEqual(old, v) {
			keys = append(keys, k)
		}
	}
	for k := range have {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}
