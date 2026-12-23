// SPDX-License-Identifier: AGPL-3.0-only

package backlog

import (
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func deleteReq(scope, key string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpDelete, Key: key,
		Target: &gungnir.TrackerTarget{Scope: scope}}
}

func TestDelete(t *testing.T) {
	t.Run("removes only the section", func(t *testing.T) {
		scope := handwritten(t)
		before := readBack(t, scope)
		ans := Handle(deleteReq(scope, "B-002"))
		if ans.Error != nil || ans.Item != nil || ans.Op != gungnir.TrackerOpDelete || ans.Version != 1 {
			t.Fatalf("answer = %+v", ans)
		}
		section := "### B-002: second\n\nStage: active.\n\nWork in progress.\n\n"
		if !strings.Contains(before, section) {
			t.Fatal("test section is not in the file")
		}
		if got, want := readBack(t, scope), strings.Replace(before, section, "", 1); got != want {
			t.Fatalf("file = %q\nwant %q", got, want)
		}
		wantError(t, call(gungnir.TrackerOpGet, scope, "B-002"), gungnir.TrackerErrorNotFound, "B-002 is not in "+scope+"/backlog.md")
		ans = Handle(addReq(scope, "fresh", "ready", "", nil))
		if ans.Error != nil || ans.Item.Key != "B-010" {
			t.Fatalf("add answer = %+v", ans)
		}
	})
	t.Run("an item with no usable state may be deleted", func(t *testing.T) {
		scope := handwritten(t)
		if ans := Handle(deleteReq(scope, "B-003")); ans.Error != nil {
			t.Fatalf("answer = %+v", ans)
		}
		if strings.Contains(readBack(t, scope), "B-003") {
			t.Fatal("B-003 is still there")
		}
	})
	t.Run("the last section of the file", func(t *testing.T) {
		scope := scopeWith(t, "# Backlog\n\n## Open\n\n### B-001: a\n\n- **Stage:** ready\n\n### B-002: b\n\n- **Stage:** ready\n")
		if ans := Handle(deleteReq(scope, "B-002")); ans.Error != nil {
			t.Fatalf("answer = %+v", ans)
		}
		if got, want := readBack(t, scope), "# Backlog\n\n## Open\n\n### B-001: a\n\n- **Stage:** ready\n"; got != want {
			t.Fatalf("file = %q, want %q", got, want)
		}
	})
	t.Run("a key that is not there", func(t *testing.T) {
		scope := handwritten(t)
		before := readBack(t, scope)
		ans := Handle(deleteReq(scope, "B-999"))
		wantError(t, ans, gungnir.TrackerErrorNotFound, "B-999 is not in "+scope+"/backlog.md")
		if readBack(t, scope) != before {
			t.Fatal("the file changed")
		}
	})
	t.Run("no key", func(t *testing.T) {
		scope := handwritten(t)
		before := readBack(t, scope)
		wantError(t, Handle(deleteReq(scope, "")), gungnir.TrackerErrorInvalid, "delete needs a key")
		if readBack(t, scope) != before {
			t.Fatal("the file changed")
		}
	})
}
