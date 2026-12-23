// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func listReq(scope string, states ...string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpList, States: states, Target: &gungnir.TrackerTarget{Scope: scope}}
}

func listKeys(ans gungnir.TrackerAnswer) []string {
	var keys []string
	for _, it := range ans.Items {
		keys = append(keys, it.Key)
	}
	return keys
}

func TestListLiftsLimit(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	var db fakeDB
	for i := range 60 {
		db.Issues = append(db.Issues, fakeIssue{ID: fmt.Sprintf("a-%d", i), Title: "t", Status: "open"})
	}
	seedDB(t, scope, db)
	ans := Handle(listReq(scope, "open"))
	if ans.Error != nil || len(ans.Items) != 60 {
		t.Fatalf("got %d items, error %+v", len(ans.Items), ans.Error)
	}
	seen := map[string]bool{}
	for _, k := range listKeys(ans) {
		if seen[k] {
			t.Errorf("%s answered twice", k)
		}
		seen[k] = true
	}
}

func TestListStatesFilter(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{
		{ID: "a-1", Title: "t", Status: "open"},
		{ID: "a-2", Title: "t", Status: "closed"},
		{ID: "a-3", Title: "t", Status: "review"},
		{ID: "a-4", Title: "t", Status: "blocked"},
	}})
	if got := listKeys(Handle(listReq(scope, "closed", "review"))); !slices.Equal(got, []string{"a-2", "a-3"}) {
		t.Errorf("closed+review: %v", got)
	}
	ans := Handle(listReq(scope))
	if got := listKeys(ans); ans.Error != nil || !slices.Equal(got, []string{"a-1", "a-2", "a-3", "a-4"}) {
		t.Errorf("empty states: %v %+v", got, ans.Error)
	}
	ans = Handle(listReq(scope, "nothing"))
	if ans.Error != nil || ans.Items == nil || len(ans.Items) != 0 {
		t.Errorf("no match: %+v %+v", ans.Items, ans.Error)
	}
}

func TestListCallsCarryLimitAndAll(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "t", Status: "open"}}})
	Handle(listReq(scope, "open"))
	Handle(listReq(scope))
	calls := readCalls(t, scope)
	if len(calls) != 2 {
		t.Fatalf("calls: %+v", calls)
	}
	for _, c := range calls {
		j := strings.Join(c.Args, " ")
		if !strings.Contains(j, "--limit 0") || !slices.Contains(c.Args, "--all") || !slices.Contains(c.Args, "list") {
			t.Errorf("args: %v", c.Args)
		}
	}
}

func TestListFailures(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "fakebd-garbage", Status: "open"}}})
	ans := Handle(listReq(scope, "open"))
	if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable || len(ans.Items) != 0 {
		t.Errorf("garbage: %+v %+v", ans.Error, ans.Items)
	}
	// An issue that fails wire() answers no partial list.
	seedDB(t, scope, fakeDB{Issues: []fakeIssue{{ID: "a-1", Title: "t", Status: "open"}, {ID: "", Title: "t", Status: "open"}}})
	ans = Handle(listReq(scope))
	if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable || len(ans.Items) != 0 {
		t.Errorf("bad issue: %+v %+v", ans.Error, ans.Items)
	}
	// bd fails: a scope without a database.
	ans = Handle(listReq(t.TempDir()))
	if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable || strings.Contains(ans.Error.Message, "\n") || ans.Error.Message == "" || len(ans.Items) != 0 {
		t.Errorf("bd failure: %+v", ans.Error)
	}
}
