// SPDX-License-Identifier: AGPL-3.0-only

// Package fakegithub is a fake GitHub REST API for tests.
package fakegithub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Request is one request the fake received.
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   string
}

// Issue is an issue or, with PullRequest set, a pull request of a fake repository.
type Issue struct {
	Number      int
	NodeID      string
	Title       string
	Body        *string // nil is JSON null
	State       string  // open or closed
	StateReason string  // left out when empty
	Labels      []string
	HTMLURL     string
	PullRequest bool
}

type repo struct {
	private *bool
	issues  map[int]Issue
}

// Fake is a running fake GitHub API.
type Fake struct {
	srv *httptest.Server

	mu          sync.Mutex
	repos       map[string]repo
	token       string
	rateLimited bool
	refuseWrite bool
	redirects   map[string]string
	failPages   map[int]bool
	nextBase    string
	requests    []Request
}

// New starts a fake. Close it when done.
func New() *Fake {
	f := &Fake{repos: map[string]repo{}, redirects: map[string]string{}, failPages: map[int]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Close stops the server.
func (f *Fake) Close() { f.srv.Close() }

// URL is the API base of the fake.
func (f *Fake) URL() string { return f.srv.URL }

// AddRepo adds a repository; a nil private leaves the field out of its JSON.
func (f *Fake) AddRepo(owner, name string, private *bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[owner+"/"+name] = repo{private: private, issues: map[int]Issue{}}
}

// AddIssue adds an issue to a repository added with AddRepo.
func (f *Fake) AddIssue(owner, name string, is Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[owner+"/"+name].issues[is.Number] = is
}

// SetToken sets the token the fake accepts; a request without the matching bearer is refused with 401. With no token set, a request with no credential is accepted.
func (f *Fake) SetToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
}

// SetRateLimited makes every request answer 403 with x-ratelimit-remaining: 0.
func (f *Fake) SetRateLimited(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rateLimited = on
}

// SetWriteRefused makes every POST, PATCH and DELETE answer 403 as a token without write access does.
func (f *Fake) SetWriteRefused(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuseWrite = on
}

// Redirect makes a GET of path answer 307 to location.
func (f *Fake) Redirect(path, location string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redirects[path] = location
}

// FailPage makes the issue list answer 500 for page n.
func (f *Fake) FailPage(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPages[n] = true
}

// SetNextBase makes the Link header of the issue list point its next page at base instead of the fake.
func (f *Fake) SetNextBase(base string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextBase = base
}

// Requests returns every request received so far.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: string(raw)})
	if loc, ok := f.redirects[r.URL.Path]; ok {
		http.Redirect(w, r, loc, http.StatusTemporaryRedirect)
		return
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+f.token && (f.token != "" || got != "") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Bad credentials"})
		return
	}
	if f.rateLimited {
		w.Header().Set("x-ratelimit-remaining", "0")
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "API rate limit exceeded"})
		return
	}
	if f.refuseWrite && (r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration"})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.Method == http.MethodPatch && len(parts) == 5 && parts[0] == "repos" && parts[3] == "issues" {
		f.patch(w, parts, raw)
		return
	}
	if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "repos" {
		rp, ok := f.repos[parts[1]+"/"+parts[2]]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		body := map[string]any{
			"full_name":   parts[1] + "/" + parts[2],
			"permissions": map[string]any{"admin": false},
		}
		if rp.private != nil {
			body["private"] = *rp.private
		}
		writeJSON(w, http.StatusOK, body)
		return
	}
	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "issues" {
		if rp, ok := f.repos[parts[1]+"/"+parts[2]]; ok {
			f.list(w, r, rp)
			return
		}
	}
	if r.Method == http.MethodGet && len(parts) == 5 && parts[0] == "repos" && parts[3] == "issues" {
		n, err := strconv.Atoi(parts[4])
		is, ok := f.repos[parts[1]+"/"+parts[2]].issues[n]
		if err == nil && ok {
			writeJSON(w, http.StatusOK, issueJSON(is))
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
}

// patch applies an issue update: labels replace the set; closing without a reason gives completed; reopening sets reopened.
func (f *Fake) patch(w http.ResponseWriter, parts []string, raw []byte) {
	rp := f.repos[parts[1]+"/"+parts[2]]
	n, err := strconv.Atoi(parts[4])
	is, ok := rp.issues[n]
	if err != nil || !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
		return
	}
	var in struct {
		Title       *string   `json:"title"`
		Body        *string   `json:"body"`
		State       *string   `json:"state"`
		StateReason *string   `json:"state_reason"`
		Labels      *[]string `json:"labels"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	if in.Title != nil {
		is.Title = *in.Title
	}
	if in.Body != nil {
		is.Body = in.Body
	}
	if in.Labels != nil {
		is.Labels = *in.Labels
	}
	if in.State != nil && *in.State != is.State {
		is.State = *in.State
		switch {
		case is.State == "open":
			is.StateReason = "reopened"
		case in.StateReason != nil:
			is.StateReason = *in.StateReason
		default:
			is.StateReason = "completed"
		}
	} else if in.State != nil && in.StateReason != nil && is.State == "closed" {
		is.StateReason = *in.StateReason
	}
	rp.issues[n] = is
	writeJSON(w, http.StatusOK, issueJSON(is))
}

// list serves one page of the issues, newest first, pull requests included.
func (f *Fake) list(w http.ResponseWriter, r *http.Request, rp repo) {
	q := r.URL.Query()
	perPage, err := strconv.Atoi(q.Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = 30
	}
	perPage = min(perPage, 100)
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	if f.failPages[page] {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": "boom"})
		return
	}
	state := q.Get("state")
	var all []Issue
	for _, is := range rp.issues {
		if state == "" || state == "open" || state == "closed" {
			want := state
			if want == "" {
				want = "open"
			}
			if is.State != want {
				continue
			}
		}
		all = append(all, is)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Number > all[j].Number })
	start := min((page-1)*perPage, len(all))
	end := min(start+perPage, len(all))
	out := []map[string]any{}
	for _, is := range all[start:end] {
		out = append(out, issueJSON(is))
	}
	if end < len(all) {
		base := f.srv.URL
		if f.nextBase != "" {
			base = f.nextBase
		}
		next := url.Values{"state": {state}, "per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page + 1)}}
		w.Header().Set("Link", "<"+base+r.URL.Path+"?"+next.Encode()+">; rel=\"next\"")
	}
	writeJSON(w, http.StatusOK, out)
}

func issueJSON(is Issue) map[string]any {
	labels := []map[string]any{}
	for _, l := range is.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	m := map[string]any{
		"number": is.Number, "node_id": is.NodeID, "title": is.Title, "body": is.Body,
		"state": is.State, "labels": labels, "html_url": is.HTMLURL,
	}
	if is.StateReason != "" {
		m["state_reason"] = is.StateReason
	}
	if is.PullRequest {
		m["pull_request"] = map[string]any{"url": is.HTMLURL}
	}
	return m
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
