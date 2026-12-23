// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func updateReq(scope, key string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpUpdate, Key: key,
		Target: &gungnir.TrackerTarget{Scope: scope},
	}
}

func seedOne(t *testing.T, scope string, mod func(*fakeDB)) {
	t.Helper()
	prio := 1
	db := fakeDB{Next: 2, Issues: []fakeIssue{
		{ID: "bd-1", Title: "old", Description: "old body", Status: "open", Priority: &prio, Labels: []string{"x"}},
	}}
	if mod != nil {
		mod(&db)
	}
	seedDB(t, scope, db)
}

func wantOK(t *testing.T, ans gungnir.TrackerAnswer) {
	t.Helper()
	if ans.Error != nil || ans.Item != nil || ans.Items != nil || ans.Version != 1 || ans.Op != gungnir.TrackerOpUpdate {
		t.Fatalf("answer: %+v", ans)
	}
}

func updateCalls(t *testing.T, scope string) [][]string {
	t.Helper()
	var out [][]string
	for _, c := range readCalls(t, scope) {
		if len(c.Args) > 1 && c.Args[1] == "update" {
			out = append(out, c.Args)
		}
	}
	return out
}

func TestUpdateEdit(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	body := "new body"
	req := updateReq(scope, "bd-1")
	req.Title, req.Body, req.State = "new", &body, "in_progress"
	wantOK(t, Handle(req))
	is := readDB(t, scope).Issues[0]
	if is.Title != "new" || is.Description != body || is.Status != "in_progress" {
		t.Errorf("issue %+v", is)
	}
	if is.Priority == nil || *is.Priority != 1 || len(is.Labels) != 1 {
		t.Errorf("other fields changed: %+v", is)
	}
	if calls := updateCalls(t, scope); len(calls) != 1 {
		t.Errorf("update calls: %v", calls)
	}
}

func TestUpdateEmptyBody(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	empty := ""
	req := updateReq(scope, "bd-1")
	req.Body = &empty
	wantOK(t, Handle(req))
	is := readDB(t, scope).Issues[0]
	if is.Description != "" || is.Title != "old" || is.Status != "open" {
		t.Errorf("issue %+v", is)
	}
}

func TestUpdateMoved(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, func(db *fakeDB) { db.Issues[0].Status = "in_progress" })
	req := updateReq(scope, "bd-1")
	req.Expected, req.Title, req.State = "open", "new", "closed"
	ans := Handle(req)
	wantError(t, ans, gungnir.TrackerErrorMoved)
	if ans.Error.State != "in_progress" || ans.Error.Message != "bd-1 is in_progress, not open" {
		t.Errorf("error %+v", ans.Error)
	}
	if is := readDB(t, scope).Issues[0]; is.Title != "old" || is.Status != "in_progress" {
		t.Errorf("issue changed: %+v", is)
	}
	if calls := updateCalls(t, scope); len(calls) != 0 {
		t.Errorf("update calls: %v", calls)
	}
}

func TestUpdateExpectedMatches(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-1")
	req.Expected, req.State = "open", "closed"
	wantOK(t, Handle(req))
	if is := readDB(t, scope).Issues[0]; is.Status != "closed" {
		t.Errorf("status %q", is.Status)
	}
}

func TestUpdateUnknownState(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-1")
	req.State = "nonsense"
	ans := Handle(req)
	wantError(t, ans, gungnir.TrackerErrorUnknownState)
	if ans.Error.Message != "bd has no status nonsense" {
		t.Errorf("message %q", ans.Error.Message)
	}
	if is := readDB(t, scope).Issues[0]; is.Status != "open" {
		t.Errorf("status %q", is.Status)
	}
}

func TestUpdateTransitionRefused(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, func(db *fakeDB) { db.RefuseStatus = true })
	req := updateReq(scope, "bd-1")
	req.State, req.Title = "closed", "new"
	ans := Handle(req)
	wantError(t, ans, gungnir.TrackerErrorTransitionRefused)
	if !strings.Contains(ans.Error.Message, "status change refused by workflow rule") {
		t.Errorf("message %q", ans.Error.Message)
	}
	if is := readDB(t, scope).Issues[0]; is.Status != "open" || is.Title != "old" {
		t.Errorf("issue %+v", is)
	}
}

func TestUpdateNotFound(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-99")
	req.Title, req.Comment, req.ID = "x", "c", "c1"
	wantError(t, Handle(req), gungnir.TrackerErrorNotFound)
	c := updateReq(scope, "bd-99")
	c.Comment, c.ID = "c", "c1"
	wantError(t, Handle(c), gungnir.TrackerErrorNotFound)
}

func TestUpdateCommentOnce(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-1")
	req.Comment, req.ID = "hello", "c-1"
	wantOK(t, Handle(req))
	wantOK(t, Handle(req))
	if cs := readDB(t, scope).Issues[0].Comments; len(cs) != 1 || !strings.HasPrefix(cs[0].Text, "hello\n") ||
		!strings.HasSuffix(cs[0].Text, "\n<!-- ygg-comment-id: c-1 -->") {
		t.Errorf("comments %+v", cs)
	}
	other := req
	other.ID = "c-2"
	wantOK(t, Handle(other))
	if cs := readDB(t, scope).Issues[0].Comments; len(cs) != 2 {
		t.Errorf("comments %+v", cs)
	}
}

func TestUpdateCommentRefused(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, func(db *fakeDB) { db.RefuseComments = true })
	req := updateReq(scope, "bd-1")
	req.Comment, req.ID = "hello", "c-1"
	wantError(t, Handle(req), gungnir.TrackerErrorUnreachable)
}

func TestUpdateInvalid(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	nul := "a\x00b"
	with := func(f func(*gungnir.TrackerRequest)) gungnir.TrackerRequest {
		r := updateReq(scope, "bd-1")
		f(&r)
		return r
	}
	for name, req := range map[string]gungnir.TrackerRequest{
		"nul title":  with(func(r *gungnir.TrackerRequest) { r.Title = "a\x00b" }),
		"lf title":   with(func(r *gungnir.TrackerRequest) { r.Title = "a\nb" }),
		"cr title":   with(func(r *gungnir.TrackerRequest) { r.Title = "a\rb" }),
		"nul body":   with(func(r *gungnir.TrackerRequest) { r.Body = &nul }),
		"nul cmt":    with(func(r *gungnir.TrackerRequest) { r.Comment, r.ID = "a\x00b", "c" }),
		"no cmt id":  with(func(r *gungnir.TrackerRequest) { r.Comment = "c" }),
		"nul cmt id": with(func(r *gungnir.TrackerRequest) { r.Comment, r.ID = "c", "a\x00" }),
	} {
		ans := Handle(req)
		wantError(t, ans, gungnir.TrackerErrorInvalid)
		if name == "no cmt id" && ans.Error.Message != "a comment needs an id" {
			t.Errorf("message %q", ans.Error.Message)
		}
	}
	if calls := readCalls(t, scope); len(calls) != 0 {
		t.Errorf("bd was called: %+v", calls)
	}
}

func TestUpdateDashArguments(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-1")
	req.Comment, req.ID, req.Title = "- item", "c-1", "new"
	wantOK(t, Handle(req))
	if db := readDB(t, scope).Issues[0]; len(db.Comments) != 1 || !strings.HasPrefix(db.Comments[0].Text, "- item\n") || db.Title != "new" {
		t.Errorf("issue %+v", db)
	}
	wantError(t, Handle(updateReq(scope, "-x")), gungnir.TrackerErrorNotFound)
}
