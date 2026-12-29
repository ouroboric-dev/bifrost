// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func blocks(issue, blocker string) fakeDep {
	return fakeDep{IssueID: issue, DependsOnID: blocker, Type: "blocks"}
}

func parentChild(issue, parent string) fakeDep {
	return fakeDep{IssueID: issue, DependsOnID: parent, Type: "parent-child"}
}

func TestGetBlockedByOpenBlocker(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-2", Title: "child", Status: "open", Deps: []fakeDep{blocks("a-2", "a-1")}},
		{ID: "a-1", Title: "blocker", Status: "open"},
	}})
	ans := Handle(getReq(scope, "a-2"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.DependsOn, []string{"a-1"}) || !slices.Equal(ans.Item.BlockedBy, []string{"a-1"}) {
		t.Errorf("depends_on %q blocked_by %q", ans.Item.DependsOn, ans.Item.BlockedBy)
	}
}

func TestGetClosedBlockerDoesNotBlock(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-2", Title: "child", Status: "open", Deps: []fakeDep{blocks("a-2", "a-1")}},
		{ID: "a-1", Title: "blocker", Status: "closed"},
	}})
	ans := Handle(getReq(scope, "a-2"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if len(ans.Item.BlockedBy) != 0 {
		t.Errorf("blocked_by %q, want empty", ans.Item.BlockedBy)
	}
	if !slices.Equal(ans.Item.DependsOn, []string{"a-1"}) {
		t.Errorf("depends_on %q", ans.Item.DependsOn)
	}
}

func TestGetCustomStatusBlockerStillBlocks(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-2", Title: "child", Status: "open", Deps: []fakeDep{blocks("a-2", "a-1")}},
		// Only "closed" frees the item: a custom status, even one that reads
		// as done, still blocks.
		{ID: "a-1", Title: "blocker", Status: "custom-done"},
	}})
	ans := Handle(getReq(scope, "a-2"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.BlockedBy, []string{"a-1"}) {
		t.Errorf("blocked_by %q, want [a-1]", ans.Item.BlockedBy)
	}
}

func TestGetParentBlockedBlocksChild(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "c-1", Title: "child", Status: "open", Deps: []fakeDep{
			blocks("c-1", "own-1"),
			parentChild("c-1", "p-1"),
		}},
		{ID: "own-1", Title: "own blocker", Status: "open"},
		{ID: "p-1", Title: "parent", Status: "open", Deps: []fakeDep{blocks("p-1", "p-blocker")}},
		{ID: "p-blocker", Title: "parent blocker", Status: "open"},
	}})
	ans := Handle(getReq(scope, "c-1"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.BlockedBy, []string{"own-1", "p-blocker"}) {
		t.Errorf("blocked_by %q, want [own-1 p-blocker]", ans.Item.BlockedBy)
	}
}

func TestGetGrandparentBlockedBlocksChild(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "c-1", Title: "child", Status: "open", Deps: []fakeDep{parentChild("c-1", "p-1")}},
		{ID: "p-1", Title: "parent", Status: "open", Deps: []fakeDep{parentChild("p-1", "g-1")}},
		{ID: "g-1", Title: "grandparent", Status: "open", Deps: []fakeDep{blocks("g-1", "g-blocker")}},
		{ID: "g-blocker", Title: "blocker", Status: "open"},
	}})
	ans := Handle(getReq(scope, "c-1"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.BlockedBy, []string{"g-blocker"}) {
		t.Errorf("blocked_by %q, want [g-blocker]", ans.Item.BlockedBy)
	}
}

func TestGetSharedBlockerNamedOnce(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "c-1", Title: "child", Status: "open", Deps: []fakeDep{
			blocks("c-1", "shared"), parentChild("c-1", "p-1"),
		}},
		{ID: "p-1", Title: "parent", Status: "open", Deps: []fakeDep{blocks("p-1", "shared")}},
		{ID: "shared", Title: "blocker", Status: "open"},
	}})
	ans := Handle(getReq(scope, "c-1"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.BlockedBy, []string{"shared"}) {
		t.Errorf("blocked_by %q, want [shared]", ans.Item.BlockedBy)
	}
}

func TestGetParentCycleDoesNotLoop(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-1", Title: "a", Status: "open", Deps: []fakeDep{parentChild("a-1", "b-1")}},
		{ID: "b-1", Title: "b", Status: "open", Deps: []fakeDep{
			parentChild("b-1", "a-1"), blocks("b-1", "x-1"),
		}},
		{ID: "x-1", Title: "blocker", Status: "open"},
	}})
	ans := Handle(getReq(scope, "a-1"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if !slices.Equal(ans.Item.BlockedBy, []string{"x-1"}) {
		t.Errorf("blocked_by %q, want [x-1]", ans.Item.BlockedBy)
	}
}

func TestGetMissingBlockerIsUnreachable(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-2", Title: "child", Status: "open", Deps: []fakeDep{blocks("a-2", "gone-1")}},
	}})
	wantError(t, Handle(getReq(scope, "a-2")), gungnir.TrackerErrorUnreachable)
}

func TestGetMissingParentIsUnreachable(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-2", Title: "child", Status: "open", Deps: []fakeDep{parentChild("a-2", "gone-1")}},
	}})
	wantError(t, Handle(getReq(scope, "a-2")), gungnir.TrackerErrorUnreachable)
}

func TestGetEpicTypeFlowsThroughWire(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "e-1", Title: "epic", Status: "open", IssueType: "epic"},
	}})
	ans := Handle(getReq(scope, "e-1"))
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	if ans.Item.Type != "epic" {
		t.Errorf("type %q, want epic", ans.Item.Type)
	}
}

func TestBdIssueTypeToleratesBothSpellings(t *testing.T) {
	for _, doc := range []string{
		`{"id":"x-1","title":"t","status":"open","issue_type":"epic"}`,
		`{"id":"x-1","title":"t","status":"open","type":"bug"}`,
	} {
		var is bdIssue
		if err := json.Unmarshal([]byte(doc), &is); err != nil {
			t.Fatal(err)
		}
		w, err := is.wire()
		if err != nil {
			t.Fatal(err)
		}
		if w.Type == "" {
			t.Errorf("%s: type lost", doc)
		}
	}
}

func TestListDoesNotFillBlockedBy(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-2", Title: "child", Status: "open", Deps: []fakeDep{blocks("a-2", "a-1")}},
		{ID: "a-1", Title: "blocker", Status: "open"},
	}})
	ans := Handle(listReq(scope, "open"))
	if ans.Error != nil || len(ans.Items) != 2 {
		t.Fatalf("answer: %+v items %d", ans.Error, len(ans.Items))
	}
	for _, it := range ans.Items {
		if len(it.BlockedBy) != 0 {
			t.Errorf("%s blocked_by %q, want empty on list", it.Key, it.BlockedBy)
		}
	}
	if calls := readCalls(t, scope); len(calls) != 1 {
		t.Errorf("list made %d bd calls, want 1 (no per-blocker fetch)", len(calls))
	}
}

func TestDescribeNamesBlockedByAndType(t *testing.T) {
	ans := Handle(gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpDescribe})
	if ans.Error != nil {
		t.Fatalf("answer: %+v", ans.Error)
	}
	for _, want := range []string{"blocked_by", "type"} {
		if !slices.Contains(ans.Fields, want) {
			t.Errorf("fields %v, want %s", ans.Fields, want)
		}
	}
}
