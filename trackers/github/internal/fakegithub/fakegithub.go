// SPDX-License-Identifier: AGPL-3.0-only

// Package fakegithub is a fake GitHub REST API for tests.
package fakegithub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// Request is one request the fake received.
type Request struct {
	Method string
	Path   string
	Header http.Header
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
	redirects   map[string]string
	requests    []Request
}

// New starts a fake. Close it when done.
func New() *Fake {
	f := &Fake{repos: map[string]repo{}, redirects: map[string]string{}}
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

// Redirect makes a GET of path answer 307 to location.
func (f *Fake) Redirect(path, location string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redirects[path] = location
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
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone()})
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
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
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
