// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

const testToken = "not-a-real-token-1234"

func getReq(scope, key string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpGet, Key: key, Target: &gungnir.TrackerTarget{Scope: scope}}
}

func wantError(t *testing.T, ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind) {
	t.Helper()
	if ans.Error == nil || ans.Error.Kind != kind || ans.Item != nil {
		t.Fatalf("want error %s, got %+v item %+v", kind, ans.Error, ans.Item)
	}
	out, _ := json.Marshal(ans)
	if strings.Contains(string(out), testToken) {
		t.Errorf("the answer holds the token: %s", out)
	}
}

func TestGetPinsScopeDatabase(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	t.Setenv("YGG_TRACKER_TOKEN", testToken)
	a, b := t.TempDir(), t.TempDir()
	seedDB(t, a, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "from A", Status: "open"}}})
	seedDB(t, b, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "from B", Status: "open"}}})
	t.Setenv("BEADS_DIR", filepath.Join(b, ".beads"))
	t.Setenv("BEADS_DB", filepath.Join(b, ".beads", "fakebd.json"))

	ans := Handle(getReq(a, "a-1"))
	if ans.Error != nil || ans.Item == nil || ans.Item.Title != "from A" {
		t.Fatalf("got %+v %+v", ans.Error, ans.Item)
	}
	calls := readCalls(t, a)
	if len(calls) != 1 {
		t.Fatalf("calls in A: %+v", calls)
	}
	c := calls[0]
	wantDir, _ := filepath.EvalSymlinks(a)
	gotDir, _ := filepath.EvalSymlinks(c.Dir)
	if gotDir != wantDir || c.BeadsDir != filepath.Join(a, ".beads") || c.BeadsDB != "" || c.HasToken {
		t.Errorf("call: %+v", c)
	}
	if got := readCalls(t, b); len(got) != 0 {
		t.Errorf("B was read: %+v", got)
	}
	if got := readDB(t, a); len(got.Issues) != 1 || got.Issues[0].Title != "from A" {
		t.Errorf("get changed A: %+v", got)
	}
	out, _ := json.Marshal(ans)
	if strings.Contains(string(out), testToken) {
		t.Error("token in answer")
	}
}

func TestGetScopeWithoutDatabaseIsUnreachable(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	t.Setenv("YGG_TRACKER_TOKEN", testToken)
	a := t.TempDir()
	seedDB(t, a, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "x", Status: "open"}}})
	sub := filepath.Join(a, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	wantError(t, Handle(getReq(sub, "a-1")), gungnir.TrackerErrorUnreachable)
	if got := readCalls(t, a); len(got) != 0 {
		t.Errorf("the parent was read: %+v", got)
	}
}

func TestGetNotFound(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	t.Setenv("YGG_TRACKER_TOKEN", testToken)
	a := t.TempDir()
	seedDB(t, a, fakeDB{})
	wantError(t, Handle(getReq(a, "nope-1")), gungnir.TrackerErrorNotFound)
}

func TestGetNoBD(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("YGG_TRACKER_TOKEN", testToken)
	ans := Handle(getReq(t.TempDir(), "a-1"))
	wantError(t, ans, gungnir.TrackerErrorUnreachable)
	if !strings.Contains(ans.Error.Message, "bd was not found") {
		t.Errorf("message %q", ans.Error.Message)
	}
}

func TestGetGarbageOutput(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	t.Setenv("YGG_TRACKER_TOKEN", testToken)
	a := t.TempDir()
	seedDB(t, a, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "fakebd-garbage", Status: "open"}}})
	ans := Handle(getReq(a, "a-1"))
	wantError(t, ans, gungnir.TrackerErrorUnreachable)
	if ans.Error.Message != "bd show answered output this adapter cannot read" {
		t.Errorf("message %q", ans.Error.Message)
	}
}

func TestGetMapsFields(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	t.Setenv("YGG_TRACKER_TOKEN", testToken)
	a := t.TempDir()
	p := 1
	seedDB(t, a, fakeDB{Issues: []fakeIssue{
		{
			ID: "a-2", Title: "T", Description: "the body", Status: "in_progress", Priority: &p,
			Labels: []string{"x", "y"},
			Deps: []fakeDep{
				{IssueID: "a-2", DependsOnID: "a-1", Type: "blocks"},
				{IssueID: "a-2", DependsOnID: "a-0", Type: "parent-child"},
			},
		},
		// The open blocker and the parent are fetched to fill blocked_by.
		{ID: "a-1", Title: "blocker", Status: "open"},
		{ID: "a-0", Title: "parent", Status: "open"},
	}})
	ans := Handle(getReq(a, "a-2"))
	want := gungnir.TrackerWireItem{
		Ref: "a-2", Key: "a-2", Title: "T", Body: "the body", State: "in_progress", Priority: "P1",
		Labels: []string{"x", "y"}, DependsOn: []string{"a-1"}, BlockedBy: []string{"a-1"}, Parent: "a-0",
	}
	if ans.Error != nil || ans.Item == nil || !reflect.DeepEqual(*ans.Item, want) {
		t.Fatalf("got %+v %+v", ans.Error, ans.Item)
	}
}
