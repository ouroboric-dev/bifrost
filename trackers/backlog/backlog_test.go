// SPDX-License-Identifier: AGPL-3.0-only

package backlog

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func scopeWith(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backlog.md"), []byte(content), 0o600); err != nil { //nolint:gosec // test file in a temporary folder
		t.Fatal(err)
	}
	return dir
}

func handwritten(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/handwritten.md")
	if err != nil {
		t.Fatal(err)
	}
	return scopeWith(t, string(data))
}

func call(op gungnir.TrackerOp, scope, key string, states ...string) gungnir.TrackerAnswer {
	req := gungnir.TrackerRequest{Version: 1, Op: op, Key: key, States: states}
	if scope != "-" {
		req.Target = &gungnir.TrackerTarget{Scope: scope}
	}
	return Handle(req)
}

func wantError(t *testing.T, ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind, msg string) {
	t.Helper()
	if ans.Error == nil || ans.Error.Kind != kind || ans.Error.Message != msg {
		t.Fatalf("error = %+v, want %s %q", ans.Error, kind, msg)
	}
	if ans.Item != nil {
		t.Fatalf("item = %+v, want none", ans.Item)
	}
}

func TestGetAndList(t *testing.T) {
	t.Run("get reads an item", func(t *testing.T) {
		ans := call(gungnir.TrackerOpGet, handwritten(t), "B-001")
		want := gungnir.TrackerWireItem{Ref: "B-001", Key: "B-001", Title: "first", State: "ready",
			Body: "- one bullet\n- another bullet\n\nA closing paragraph."}
		if ans.Error != nil || ans.Item == nil || !reflect.DeepEqual(*ans.Item, want) {
			t.Fatalf("answer = %+v, item %+v", ans, ans.Item)
		}
	})
	t.Run("get of a missing key", func(t *testing.T) {
		scope := handwritten(t)
		wantError(t, call(gungnir.TrackerOpGet, scope, "B-099"), gungnir.TrackerErrorNotFound,
			"B-099 is not in "+filepath.Join(scope, "backlog.md"))
	})
	t.Run("get needs a key", func(t *testing.T) {
		wantError(t, call(gungnir.TrackerOpGet, handwritten(t), ""), gungnir.TrackerErrorInvalid, "get needs a key")
	})
	t.Run("get of an item without usable state", func(t *testing.T) {
		scope := handwritten(t)
		wantError(t, call(gungnir.TrackerOpGet, scope, "B-003"), gungnir.TrackerErrorInvalid, "B-003 has no Stage: line")
		wantError(t, call(gungnir.TrackerOpGet, scope, "B-004"), gungnir.TrackerErrorInvalid,
			"B-004 has Stage: open, not one of triage, ready, active, review, done, dropped")
		two := scopeWith(t, "### B-001: x\nStage: ready\nStage: done\n")
		wantError(t, call(gungnir.TrackerOpGet, two, "B-001"), gungnir.TrackerErrorInvalid, "B-001 has 2 Stage: lines")
	})
	t.Run("get with Stage: active. and the Notes heading ends B-004", func(t *testing.T) {
		ans := call(gungnir.TrackerOpGet, handwritten(t), "B-002")
		if ans.Item == nil || ans.Item.State != "active" || ans.Item.Body != "Work in progress." {
			t.Fatalf("answer = %+v", ans)
		}
	})
	t.Run("body markers give the body exactly", func(t *testing.T) {
		scope := scopeWith(t, "### B-001: x\nStage: ready\n<!-- ygg-body -->\n\n a\r\n\n<!-- /ygg-body -->\n### B-002: y\nStage: done\n<!-- ygg-body -->\n<!-- /ygg-body -->\n")
		if got := call(gungnir.TrackerOpGet, scope, "B-001").Item.Body; got != "\n a\r\n" {
			t.Fatalf("body = %q", got)
		}
		if got := call(gungnir.TrackerOpGet, scope, "B-002").Item.Body; got != "" {
			t.Fatalf("body = %q", got)
		}
	})
	t.Run("list by state", func(t *testing.T) {
		scope := scopeWith(t, "### B-001: a\nStage: ready\n### B-002: b\nStage: ready\n### B-003: c\n### B-004: d\nStage: open\n### B-005: e\nStage: ready\n### B-006: f\nStage: done\n")
		ans := call(gungnir.TrackerOpList, scope, "", "ready")
		var keys []string
		for _, it := range ans.Items {
			keys = append(keys, it.Key)
		}
		if ans.Error != nil || !reflect.DeepEqual(keys, []string{"B-001", "B-002", "B-005"}) || ans.LeftOut != 2 {
			t.Fatalf("answer = %+v keys %v", ans, keys)
		}
		if all := call(gungnir.TrackerOpList, scope, ""); len(all.Items) != 4 || all.LeftOut != 2 {
			t.Fatalf("all = %+v", all)
		}
	})
	t.Run("list of an unknown state", func(t *testing.T) {
		ans := call(gungnir.TrackerOpList, handwritten(t), "", "frozen")
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnknownState || !strings.Contains(ans.Error.Message, "frozen") ||
			!reflect.DeepEqual(ans.Error.States, []string{"triage", "ready", "active", "review", "done", "dropped"}) {
			t.Fatalf("error = %+v", ans.Error)
		}
	})
	t.Run("list that matches nothing", func(t *testing.T) {
		ans := call(gungnir.TrackerOpList, handwritten(t), "", "review")
		data, err := Encode(ans)
		if err != nil || !strings.Contains(string(data), `"items":[]`) {
			t.Fatalf("data = %s, err %v", data, err)
		}
	})
	t.Run("no target", func(t *testing.T) {
		wantError(t, call(gungnir.TrackerOpGet, "-", "B-001"), gungnir.TrackerErrorInvalid, "the request has no target.scope")
		wantError(t, call(gungnir.TrackerOpList, "", ""), gungnir.TrackerErrorInvalid, "the request has no target.scope")
	})
	t.Run("no backlog.md", func(t *testing.T) {
		dir := t.TempDir()
		wantError(t, call(gungnir.TrackerOpGet, dir, "B-001"), gungnir.TrackerErrorInvalid,
			filepath.Join(dir, "backlog.md")+" does not exist")
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("folder holds %v", entries)
		}
	})
	t.Run("backlog.md is a folder", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "backlog.md"), 0o750); err != nil {
			t.Fatal(err)
		}
		wantError(t, call(gungnir.TrackerOpList, dir, ""), gungnir.TrackerErrorInvalid,
			filepath.Join(dir, "backlog.md")+" is not a file")
	})
	t.Run("get and list write nothing", func(t *testing.T) {
		scope := handwritten(t)
		before, _ := os.ReadFile(filepath.Join(scope, "backlog.md")) //nolint:gosec // test file in a temporary folder
		call(gungnir.TrackerOpGet, scope, "B-001")
		call(gungnir.TrackerOpList, scope, "")
		after, _ := os.ReadFile(filepath.Join(scope, "backlog.md")) //nolint:gosec // test file in a temporary folder
		if string(before) != string(after) {
			t.Fatal("file changed")
		}
	})
}
