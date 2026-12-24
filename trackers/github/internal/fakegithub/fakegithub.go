// SPDX-License-Identifier: AGPL-3.0-only

// Package fakegithub is a fake GitHub REST API for tests.
package fakegithub

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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

type comment struct {
	id     int
	number int
	body   string
}

type repo struct {
	private  *bool
	admin    bool
	issues   map[int]Issue
	deleted  map[int]bool
	comments []comment
	labels   map[string]string // the first spelling of each label, by its lower case
}

type redirect struct {
	location   string
	status     int
	writesOnly bool
}

// Fake is a running fake GitHub API.
type Fake struct {
	srv *httptest.Server

	mu          sync.Mutex
	repos       map[string]repo
	token       string
	rateLimited bool
	refuseWrite bool
	redirects   map[string]redirect
	secondary   bool
	retryAfter  string
	failPages   map[int]bool
	nextBase    string
	requests    []Request
	commentSeq  int
	listLag     int
}

// New starts a fake. Close it when done.
func New() *Fake {
	f := &Fake{repos: map[string]repo{}, redirects: map[string]redirect{}, failPages: map[int]bool{}}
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
	f.repos[owner+"/"+name] = repo{private: private, issues: map[int]Issue{}, deleted: map[int]bool{}, labels: map[string]string{}}
}

// SetAdmin sets whether the token has admin rights on a repository; a new repository says false.
func (f *Fake) SetAdmin(owner, name string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rp := f.repos[owner+"/"+name]
	rp.admin = on
	f.repos[owner+"/"+name] = rp
}

// SetListLag leaves the n newest issues and pull requests out of the list of issues, as GitHub does for a moment after
// one is opened. Each is still answered by its number.
func (f *Fake) SetListLag(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listLag = n
}

// spelled is names as the repository keeps them: GitHub has one label for every letter case of a name, spelled as it
// was first, and an issue holds it once.
func (rp repo) spelled(names []string) []string {
	var out []string
	for _, name := range names {
		low := strings.ToLower(name)
		if rp.labels[low] == "" {
			rp.labels[low] = name
		}
		if !slices.Contains(out, rp.labels[low]) {
			out = append(out, rp.labels[low])
		}
	}
	return out
}

// Label puts a label on an issue; key is owner/name#number. An unknown issue is left as it is.
func (f *Fake) Label(key, word string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path, num, ok := strings.Cut(key, "#")
	n, err := strconv.Atoi(num)
	if !ok || err != nil {
		return
	}
	is, ok := f.repos[path].issues[n]
	if !ok {
		return
	}
	is.Labels = f.repos[path].spelled(append(is.Labels, word))
	f.repos[path].issues[n] = is
}

// Issue returns an issue of a repository; a deleted issue is not found.
func (f *Fake) Issue(owner, name string, number int) (Issue, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, ok := f.repos[owner+"/"+name].issues[number]
	return is, ok
}

// AddIssue adds an issue to a repository added with AddRepo.
func (f *Fake) AddIssue(owner, name string, is Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	is.Labels = f.repos[owner+"/"+name].spelled(is.Labels)
	f.repos[owner+"/"+name].issues[is.Number] = is
}

// AddComment adds a comment to an issue and returns its id.
func (f *Fake) AddComment(owner, name string, number int, body string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addComment(owner+"/"+name, number, body)
}

func (f *Fake) addComment(key string, number int, body string) int {
	f.commentSeq++
	rp := f.repos[key]
	rp.comments = append(rp.comments, comment{id: f.commentSeq, number: number, body: body})
	f.repos[key] = rp
	return f.commentSeq
}

// Comments returns the bodies of the comments of an issue, oldest first.
func (f *Fake) Comments(owner, name string, number int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.repos[owner+"/"+name].comments {
		if c.number == number {
			out = append(out, c.body)
		}
	}
	return out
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

// Redirect makes every request of path answer 307 to location.
func (f *Fake) Redirect(path, location string) {
	f.RedirectStatus(path, location, http.StatusTemporaryRedirect)
}

// RedirectStatus is Redirect with a status of the caller's choice.
func (f *Fake) RedirectStatus(path, location string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redirects[path] = redirect{location: location, status: status}
}

// RedirectWrites is RedirectStatus for the POST and PATCH requests of path only.
func (f *Fake) RedirectWrites(path, location string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redirects[path] = redirect{location: location, status: status, writesOnly: true}
}

// SetSecondaryLimit makes every request answer 403 as GitHub's secondary rate limit does, with a retry-after header
// when retryAfter is not empty.
func (f *Fake) SetSecondaryLimit(retryAfter string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secondary, f.retryAfter = true, retryAfter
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
	if loc, ok := f.redirects[r.URL.Path]; ok && (!loc.writesOnly || r.Method != http.MethodGet) {
		http.Redirect(w, r, loc.location, loc.status)
		return
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+f.token && (f.token != "" || got != "") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Bad credentials"})
		return
	}
	if f.secondary {
		message := "Forbidden"
		if f.retryAfter != "" {
			w.Header().Set("retry-after", f.retryAfter)
		} else {
			message = "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."
		}
		writeJSON(w, http.StatusForbidden, map[string]any{"message": message})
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
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		f.graphql(w, raw)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) == 6 && parts[0] == "repos" && parts[3] == "issues" && parts[5] == "comments" {
		if _, ok := f.repos[parts[1]+"/"+parts[2]]; ok && f.issueComments(w, r, parts, raw) {
			return
		}
	}
	if r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "repos" && parts[3] == "issues" {
		if _, ok := f.repos[parts[1]+"/"+parts[2]]; ok {
			f.create(w, parts, raw)
			return
		}
	}
	if r.Method == http.MethodPatch && len(parts) == 6 && parts[0] == "repos" && parts[3] == "issues" && parts[4] == "comments" {
		f.patchComment(w, parts, raw)
		return
	}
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
			"permissions": map[string]any{"admin": rp.admin},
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
		rp := f.repos[parts[1]+"/"+parts[2]]
		is, ok := rp.issues[n]
		if err == nil && ok {
			body := issueJSON(is)
			body["repository_url"] = f.srv.URL + "/repos/" + parts[1] + "/" + parts[2]
			writeJSON(w, http.StatusOK, body)
			return
		}
		if err == nil && rp.deleted[n] {
			writeJSON(w, http.StatusGone, map[string]any{"message": "This issue was deleted"})
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
}

// graphql serves the deleteIssue mutation, for a repository whose admin flag is true.
func (f *Fake) graphql(w http.ResponseWriter, raw []byte) {
	var in struct {
		Variables struct {
			ID string `json:"id"`
		} `json:"variables"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	for key, rp := range f.repos {
		for n, is := range rp.issues {
			if is.NodeID != in.Variables.ID {
				continue
			}
			if !rp.admin {
				writeJSON(w, http.StatusOK, map[string]any{"errors": []map[string]any{
					{"type": "FORBIDDEN", "message": "this token cannot delete issues in " + key},
				}})
				return
			}
			delete(rp.issues, n)
			rp.deleted[n] = true
			var kept []comment
			for _, c := range rp.comments {
				if c.number != n {
					kept = append(kept, c)
				}
			}
			rp.comments = kept
			f.repos[key] = rp
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"deleteIssue": map[string]any{"clientMutationId": nil}}})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"errors": []map[string]any{
		{"type": "NOT_FOUND", "message": "Could not resolve to an Issue"},
	}})
}

// issueComments serves the list and the creation of comments; it says whether it answered.
func (f *Fake) issueComments(w http.ResponseWriter, r *http.Request, parts []string, raw []byte) bool {
	key := parts[1] + "/" + parts[2]
	n, err := strconv.Atoi(parts[4])
	if _, ok := f.repos[key].issues[n]; err != nil || !ok {
		return false
	}
	switch r.Method {
	case http.MethodPost:
		var in struct {
			Body string `json:"body"`
		}
		if json.Unmarshal(raw, &in) != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "Problems parsing JSON"})
			return true
		}
		id := f.addComment(key, n, in.Body)
		writeJSON(w, http.StatusCreated, map[string]any{"id": id, "body": in.Body})
		return true
	case http.MethodGet:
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
		var all []comment
		for _, c := range f.repos[key].comments {
			if c.number == n {
				all = append(all, c)
			}
		}
		start := min((page-1)*perPage, len(all))
		end := min(start+perPage, len(all))
		out := []map[string]any{}
		for _, c := range all[start:end] {
			out = append(out, map[string]any{"id": c.id, "body": c.body})
		}
		if end < len(all) {
			base := f.srv.URL
			if f.nextBase != "" {
				base = f.nextBase
			}
			next := url.Values{"per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page + 1)}}
			w.Header().Set("Link", "<"+base+r.URL.Path+"?"+next.Encode()+">; rel=\"next\"")
		}
		writeJSON(w, http.StatusOK, out)
		return true
	}
	return false
}

// create opens an issue with the next number of the repository.
func (f *Fake) create(w http.ResponseWriter, parts []string, raw []byte) {
	rp := f.repos[parts[1]+"/"+parts[2]]
	var in struct {
		Title  string   `json:"title"`
		Body   *string  `json:"body"`
		Labels []string `json:"labels"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Title == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"})
		return
	}
	n := 1
	for k := range rp.issues {
		n = max(n, k+1)
	}
	for k := range rp.deleted { // GitHub gives no number twice
		n = max(n, k+1)
	}
	is := Issue{
		Number: n, NodeID: "NODE_" + strconv.Itoa(n), Title: in.Title, Body: in.Body, State: "open", Labels: rp.spelled(in.Labels),
		HTMLURL: f.srv.URL + "/" + parts[1] + "/" + parts[2] + "/issues/" + strconv.Itoa(n),
	}
	rp.issues[n] = is
	writeJSON(w, http.StatusCreated, issueJSON(is))
}

// patchComment replaces the body of a comment.
func (f *Fake) patchComment(w http.ResponseWriter, parts []string, raw []byte) {
	key := parts[1] + "/" + parts[2]
	id, err := strconv.Atoi(parts[5])
	var in struct {
		Body *string `json:"body"`
	}
	if err != nil || json.Unmarshal(raw, &in) != nil || in.Body == nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	rp := f.repos[key]
	for i, c := range rp.comments {
		if c.id == id {
			rp.comments[i].body = *in.Body
			writeJSON(w, http.StatusOK, map[string]any{"id": id, "body": *in.Body})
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
		is.Labels = rp.spelled(*in.Labels)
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
	newest := slices.Sorted(maps.Keys(rp.issues))
	listed := newest[:max(len(newest)-f.listLag, 0)]
	var all []Issue
	for n, is := range rp.issues {
		if !slices.Contains(listed, n) {
			continue
		}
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
