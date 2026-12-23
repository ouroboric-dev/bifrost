// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"slices"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func deleteReq(scope, key string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpDelete, Key: key,
		Target: &gungnir.TrackerTarget{Scope: scope},
	}
}

func TestDeleteRemovesIssue(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	ans := Handle(deleteReq(scope, "bd-1"))
	if ans.Error != nil || ans.Item != nil || ans.Items != nil || ans.Version != 1 || ans.Op != gungnir.TrackerOpDelete {
		t.Fatalf("answer: %+v", ans)
	}
	var found bool
	for _, c := range readCalls(t, scope) {
		if slices.Equal(c.Args, []string{"--json", "delete", "bd-1", "--force"}) {
			found = true
		}
	}
	if !found {
		t.Errorf("calls: %+v", readCalls(t, scope))
	}
	get := deleteReq(scope, "bd-1")
	get.Op = gungnir.TrackerOpGet
	if ans := Handle(get); ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorNotFound {
		t.Errorf("get after delete: %+v", ans)
	}
}

func TestDeleteUnknownKey(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	ans := Handle(deleteReq(scope, "bd-999"))
	if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorNotFound {
		t.Fatalf("answer: %+v", ans)
	}
	if len(readDB(t, scope).Issues) != 1 {
		t.Error("an issue was removed")
	}
}

func TestDeleteRefusesFlagKey(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedOne(t, scope, nil)
	ans := Handle(deleteReq(scope, "--force"))
	if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid {
		t.Fatalf("answer: %+v", ans)
	}
}
