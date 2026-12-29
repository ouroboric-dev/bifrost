// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"slices"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func addReq(scope, id, title string, body *string, state string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpAdd, ID: id, Title: title, Body: body, State: state,
		Target: &gungnir.TrackerTarget{Scope: scope},
	}
}

func TestAddOnce(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Next: 7})
	body := "the body"
	req := addReq(scope, "req-1", "first", &body, "in_progress")

	a := Handle(req)
	b := Handle(req)
	if a.Error != nil || a.Item == nil || b.Error != nil || b.Item == nil {
		t.Fatalf("answers: %+v %+v", a, b)
	}
	if a.Item.Key != "bd-7" || a.Item.Key != b.Item.Key {
		t.Errorf("keys %q %q", a.Item.Key, b.Item.Key)
	}
	if a.Item.Title != "first" || a.Item.Body != body || a.Item.State != "in_progress" {
		t.Errorf("item %+v", a.Item)
	}
	db := readDB(t, scope)
	if len(db.Issues) != 1 || db.Issues[0].ExternalRef != "ygg-add:req-1" || db.Issues[0].Status != "in_progress" {
		t.Errorf("db %+v", db.Issues)
	}
}

func TestAddBodyRoundTrip(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{})
	body := "x\tab\r\n\x01\x1b\n-"
	ans := Handle(addReq(scope, "r", "-dash title", &body, ""))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("add: %+v", ans.Error)
	}
	got := Handle(getReq(scope, ans.Item.Key))
	if got.Error != nil || got.Item.Body != body || got.Item.Title != "-dash title" || got.Item.State != "open" {
		t.Errorf("get: %+v %+v", got.Error, got.Item)
	}
}

func TestAddUnknownState(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{})
	ans := Handle(addReq(scope, "r", "t", nil, "nonsense"))
	wantError(t, ans, gungnir.TrackerErrorUnknownState)
	if ans.Error.Message != "bd has no status nonsense" {
		t.Errorf("message %q", ans.Error.Message)
	}
	if db := readDB(t, scope); len(db.Issues) != 0 {
		t.Errorf("issue left: %+v", db.Issues)
	}
}

func TestAddBDFailure(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir() // no database: bd fails
	wantError(t, Handle(addReq(scope, "r", "t", nil, "")), gungnir.TrackerErrorUnreachable)
}

func TestAddInvalid(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{})
	nul := "a\x00b"
	for name, req := range map[string]gungnir.TrackerRequest{
		"empty title": addReq(scope, "r", "", nil, ""),
		"lf title":    addReq(scope, "r", "a\nb", nil, ""),
		"cr title":    addReq(scope, "r", "a\rb", nil, ""),
		"nul title":   addReq(scope, "r", "a\x00b", nil, ""),
		"nul body":    addReq(scope, "r", "t", &nul, ""),
		"empty id":    addReq(scope, "", "t", nil, ""),
	} {
		ans := Handle(req)
		wantError(t, ans, gungnir.TrackerErrorInvalid)
		if name == "empty title" && !strings.Contains(ans.Error.Message, "the title is empty or holds a line break") {
			t.Errorf("message %q", ans.Error.Message)
		}
		if name == "empty id" && ans.Error.Message != "add needs an id" {
			t.Errorf("message %q", ans.Error.Message)
		}
	}
	if calls := readCalls(t, scope); len(calls) != 0 {
		t.Errorf("bd was called: %+v", calls)
	}
}

func TestAddRetryAppliesState(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	// A first add made the issue, then its status update failed.
	seedDB(t, scope, fakeDB{Next: 2, Issues: []fakeIssue{
		{ID: "bd-1", Title: "t", Status: "open", ExternalRef: "ygg-add:r"},
	}})
	ans := Handle(addReq(scope, "r", "t", nil, "in_progress"))
	if ans.Error != nil || ans.Item == nil || ans.Item.Key != "bd-1" || ans.Item.State != "in_progress" {
		t.Fatalf("answer: %+v %+v", ans.Error, ans.Item)
	}
	if db := readDB(t, scope); len(db.Issues) != 1 || db.Issues[0].Status != "in_progress" {
		t.Errorf("db %+v", db.Issues)
	}
}

func TestAddRetryUnknownState(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Next: 2, Issues: []fakeIssue{
		{ID: "bd-1", Title: "t", Status: "open", ExternalRef: "ygg-add:r"},
	}})
	wantError(t, Handle(addReq(scope, "r", "t", nil, "nonsense")), gungnir.TrackerErrorUnknownState)
	// This call did not make the issue, so it must not remove it.
	if db := readDB(t, scope); len(db.Issues) != 1 || db.Issues[0].Status != "open" {
		t.Errorf("db %+v", db.Issues)
	}
}

func TestAddHonoursMetadataOnce(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Next: 7})
	body := "the body"
	req := addReq(scope, "req-1", "first", &body, "in_progress")
	req.Labels, req.Type, req.Parent = []string{"web", "needs-human"}, "task", "bd-3"
	req.DependsOn = []string{"bd-4", "bd-5"}

	a := Handle(req)
	b := Handle(req)
	if a.Error != nil || b.Error != nil || a.Item == nil || b.Item == nil {
		t.Fatalf("answers: %+v %+v", a, b)
	}
	if a.Item.Key != "bd-7" || a.Item.Key != b.Item.Key {
		t.Errorf("keys %q %q", a.Item.Key, b.Item.Key)
	}
	if !slices.Equal(a.Item.Labels, []string{"web", "needs-human"}) || a.Item.Type != "task" ||
		a.Item.Parent != "bd-3" || !slices.Equal(a.Item.DependsOn, []string{"bd-4", "bd-5"}) {
		t.Errorf("answer item %+v", a.Item)
	}
	db := readDB(t, scope)
	if len(db.Issues) != 1 {
		t.Fatalf("db %+v", db.Issues)
	}
	is := db.Issues[0]
	if !slices.Equal(is.Labels, []string{"web", "needs-human"}) || is.IssueType != "task" || is.Parent != "bd-3" ||
		len(is.Deps) != 2 || is.Deps[0].DependsOnID != "bd-4" || is.Deps[1].DependsOnID != "bd-5" ||
		is.Deps[0].Type != "blocks" || is.Deps[1].Type != "blocks" {
		t.Errorf("metadata not stored: %+v", is)
	}
}

func TestAddRetryLeavesAMovedIssue(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	// The first add succeeded and a person has since moved the issue on.
	seedDB(t, scope, fakeDB{Next: 2, CustomStatuses: []string{"ready"}, Issues: []fakeIssue{
		{ID: "bd-1", Title: "t", Status: "ready", ExternalRef: "ygg-add:r"},
	}})
	ans := Handle(addReq(scope, "r", "t", nil, "open"))
	if ans.Error != nil || ans.Item == nil || ans.Item.Key != "bd-1" || ans.Item.State != "ready" {
		t.Fatalf("answer: %+v %+v", ans.Error, ans.Item)
	}
	if db := readDB(t, scope); len(db.Issues) != 1 || db.Issues[0].Status != "ready" {
		t.Errorf("db %+v", db.Issues)
	}
}
