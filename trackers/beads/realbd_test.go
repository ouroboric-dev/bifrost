// SPDX-License-Identifier: AGPL-3.0-only

package beads

// What a trial against bd 1.4.2 showed and the fake did not.

import (
	"slices"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func TestGetDependsOnFromShow(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, func(db *fakeDB) {
		db.Issues[0].Deps = []fakeDep{
			{IssueID: "bd-1", DependsOnID: "bd-2", Type: "blocks"},
			{IssueID: "bd-1", DependsOnID: "bd-3", Type: "parent-child"},
			{IssueID: "bd-1", DependsOnID: "bd-4", Type: "related"},
		}
		// The open blocker and the parent are fetched to fill blocked_by.
		db.Issues = append(db.Issues,
			fakeIssue{ID: "bd-2", Title: "blocker", Status: "open"},
			fakeIssue{ID: "bd-3", Title: "parent", Status: "open"},
		)
	})
	ans := Handle(getReq(scope, "bd-1"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.DependsOn, []string{"bd-2"}) || ans.Item.Parent != "bd-3" ||
		!slices.Equal(ans.Item.BlockedBy, []string{"bd-2"}) {
		t.Errorf("depends_on %q blocked_by %q parent %q", ans.Item.DependsOn, ans.Item.BlockedBy, ans.Item.Parent)
	}
}

func TestUpdateUnknownStatusSaidOnStdout(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-1")
	req.State = "nosuch"
	ans := Handle(req)
	wantError(t, ans, gungnir.TrackerErrorUnknownState)
}

func TestAddUnknownStatusLeavesNoIssue(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	ans := Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpAdd, Title: "new", ID: "a-1", State: "nosuch",
		Target: &gungnir.TrackerTarget{Scope: scope},
	})
	wantError(t, ans, gungnir.TrackerErrorUnknownState)
	if n := len(readDB(t, scope).Issues); n != 1 {
		t.Errorf("%d issues, want 1", n)
	}
}

// A key is the whole id. bd would take a part of one and read, change or delete the issue it starts to name.
func TestPartialKeyIsNotFound(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	for _, key := range []string{"bd-ab", "abc"} {
		for _, op := range []gungnir.TrackerOp{gungnir.TrackerOpGet, gungnir.TrackerOpUpdate, gungnir.TrackerOpDelete} {
			t.Run(string(op)+" "+key, func(t *testing.T) {
				scope := t.TempDir()
				seedOne(t, scope, func(db *fakeDB) { db.Issues[0].ID = "bd-abc" })
				req := gungnir.TrackerRequest{Version: 1, Op: op, Key: key, Target: &gungnir.TrackerTarget{Scope: scope}}
				if op == gungnir.TrackerOpUpdate {
					req.Title = "changed"
				}
				wantError(t, Handle(req), gungnir.TrackerErrorNotFound)
				db := readDB(t, scope)
				if len(db.Issues) != 1 || db.Issues[0].Title != "old" {
					t.Errorf("issues %+v", db.Issues)
				}
			})
		}
	}
}

// bd cannot edit a comment, so other text under the same id is a further comment. The last comment with the id is the
// current one: text is added unless that one already says it, also when an earlier one did.
func TestUpdateCommentOtherText(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	req := updateReq(scope, "bd-1")
	req.ID = "c-1"
	for _, text := range []string{"first", "first", "second", "second", "first", "first"} {
		req.Comment = text
		wantOK(t, Handle(req))
	}
	var got []string
	for _, c := range readDB(t, scope).Issues[0].Comments {
		got = append(got, c.Text)
	}
	const marker = "\n<!-- ygg-comment-id: c-1 -->"
	want := []string{"first" + marker, "second" + marker, "first" + marker}
	if !slices.Equal(got, want) {
		t.Errorf("comments %q, want %q", got, want)
	}
}

// A part of an id that two issues start with names none of them.
func TestAmbiguousKeyIsNotFound(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, func(db *fakeDB) {
		db.Issues[0].ID = "bd-abc"
		db.Issues = append(db.Issues, fakeIssue{ID: "bd-abd", Title: "other", Status: "open"})
	})
	wantError(t, Handle(getReq(scope, "bd-ab")), gungnir.TrackerErrorNotFound)
}
