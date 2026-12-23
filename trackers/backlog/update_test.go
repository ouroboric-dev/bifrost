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

func updateReq(scope, key string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpUpdate, Key: key, Target: &gungnir.TrackerTarget{Scope: scope}}
}

func TestUpdate(t *testing.T) {
	t.Run("moved leaves the file, matching expected sets the stage", func(t *testing.T) {
		before := "# Backlog\n\n## Open\n\n### B-600: x\n\n- **Stage:** review\n"
		scope := scopeWith(t, before)
		req := updateReq(scope, "B-600")
		req.Expected, req.State = "ready", "active"
		ans := Handle(req)
		wantError(t, ans, gungnir.TrackerErrorMoved, "B-600 is in review, not ready")
		if ans.Error.State != "review" || readBack(t, scope) != before {
			t.Fatalf("state %q, file %q", ans.Error.State, readBack(t, scope))
		}
		req.Expected = "review"
		ans = Handle(req)
		if ans.Error != nil || ans.Item != nil || ans.Version != 1 || ans.Op != gungnir.TrackerOpUpdate {
			t.Fatalf("answer = %+v", ans)
		}
		if want := strings.Replace(before, "review", "active", 1); readBack(t, scope) != want {
			t.Fatalf("file = %q", readBack(t, scope))
		}
		if got := call(gungnir.TrackerOpGet, scope, "B-600"); got.Item == nil || got.Item.State != "active" {
			t.Fatalf("get = %+v", got)
		}
	})
	t.Run("stage line of any form is rewritten", func(t *testing.T) {
		scope := handwritten(t)
		req := updateReq(scope, "B-002")
		req.State = "done"
		if ans := Handle(req); ans.Error != nil {
			t.Fatal(ans.Error)
		}
		want := strings.Replace(readHandwritten(t), "Stage: active.", "- **Stage:** done", 1)
		if readBack(t, scope) != want {
			t.Fatalf("file = %q", readBack(t, scope))
		}
	})
	t.Run("comments", func(t *testing.T) {
		before := "# Backlog\n\n## Open\n\n### B-600: x\n\n- **Stage:** ready\nsome body\n\n### B-601: y\n\n- **Stage:** ready\n"
		scope := scopeWith(t, before)
		req := updateReq(scope, "B-600")
		req.ID, req.Comment = "c1", "started\nnow"
		if ans := Handle(req); ans.Error != nil {
			t.Fatal(ans.Error)
		}
		first := "# Backlog\n\n## Open\n\n### B-600: x\n\n- **Stage:** ready\nsome body\n- **Report:** started now <!-- ygg-comment-id: c1 -->\n\n### B-601: y\n\n- **Stage:** ready\n"
		if readBack(t, scope) != first {
			t.Fatalf("file = %q", readBack(t, scope))
		}
		req.Comment = "done"
		if ans := Handle(req); ans.Error != nil {
			t.Fatal(ans.Error)
		}
		if want := strings.Replace(first, "started now", "done", 1); readBack(t, scope) != want {
			t.Fatalf("file = %q", readBack(t, scope))
		}
		// a comment without an id always adds a line; \r\n turns into one space
		req.ID, req.Comment = "", "a\r\nb\rc"
		Handle(req)
		Handle(req)
		if n := strings.Count(readBack(t, scope), "- **Report:** a b c\n"); n != 2 {
			t.Fatalf("file = %q", readBack(t, scope))
		}
		f := parse([]byte(readBack(t, scope)))
		if got, want := f.items[0].comments, []string{"done", "a b c", "a b c"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("comments = %q", got)
		}
	})
	t.Run("title and hostile body on handwritten", func(t *testing.T) {
		scope := handwritten(t)
		before := readHandwritten(t)
		req := updateReq(scope, "B-001")
		req.Title, req.Body = "renamed", strp(hostileBody)
		if ans := Handle(req); ans.Error != nil {
			t.Fatal(ans.Error)
		}
		got := readBack(t, scope)
		old := "### B-001: first\n\n- **Stage:** ready\n\n- one bullet\n- another bullet\n\nA closing paragraph.\n\n"
		if !strings.Contains(before, old) {
			t.Fatal("fixture changed")
		}
		want := strings.Replace(before, old, "### B-001: renamed\n"+bodyOpen+"\n"+hostileBody+"\n"+bodyClose+"\n- **Stage:** ready\n\n", 1)
		if got != want {
			t.Fatalf("file = %q\nwant %q", got, want)
		}
		if g := call(gungnir.TrackerOpGet, scope, "B-001"); g.Item == nil || g.Item.Body != hostileBody || g.Item.Title != "renamed" {
			t.Fatalf("get = %+v", g)
		}
		// a second body replaces the bytes inside the block
		req.Title, req.Body = "", strp("")
		Handle(req)
		want = strings.Replace(want, hostileBody, "", 1)
		if readBack(t, scope) != want {
			t.Fatalf("file = %q", readBack(t, scope))
		}
	})
	t.Run("body with no body lines goes after the stage line", func(t *testing.T) {
		scope := scopeWith(t, "## Open\n\n### B-1: x\n\n- **Stage:** ready\n\n## Done\n")
		req := updateReq(scope, "B-1")
		req.Body = strp("hi")
		Handle(req)
		want := "## Open\n\n### B-1: x\n\n- **Stage:** ready\n<!-- ygg-body -->\nhi\n<!-- /ygg-body -->\n\n## Done\n"
		if readBack(t, scope) != want {
			t.Fatalf("file = %q", readBack(t, scope))
		}
	})
	t.Run("errors leave the file", func(t *testing.T) {
		scope := handwritten(t)
		before := readHandwritten(t)
		sixMsg := func(s string) string {
			return `state "` + s + `" is not one of ` + strings.Join(stageNames(), ", ")
		}
		cases := []struct {
			name string
			mod  func(*gungnir.TrackerRequest)
			kind gungnir.TrackerErrorKind
			msg  string
		}{
			{"no key", func(r *gungnir.TrackerRequest) { r.Key = "" }, gungnir.TrackerErrorInvalid, "update needs a key"},
			{"not found", func(r *gungnir.TrackerRequest) { r.Key = "B-999" }, gungnir.TrackerErrorNotFound, "B-999 is not in " + filepath.Join(scope, "backlog.md")},
			{"no stage", func(r *gungnir.TrackerRequest) { r.Key = "B-003" }, gungnir.TrackerErrorInvalid, "B-003 has no Stage: line"},
			{"frozen", func(r *gungnir.TrackerRequest) { r.State = "frozen" }, gungnir.TrackerErrorUnknownState, sixMsg("frozen")},
			{"expected frozen", func(r *gungnir.TrackerRequest) { r.Expected = "frozen" }, gungnir.TrackerErrorUnknownState, sixMsg("frozen")},
			{"title break", func(r *gungnir.TrackerRequest) { r.Title = "a\nb" }, gungnir.TrackerErrorInvalid, "the title holds a line break"},
			{"body", func(r *gungnir.TrackerRequest) { r.Body = strp("## x") }, gungnir.TrackerErrorInvalid, "the body holds a line that starts with ## "},
			{"id", func(r *gungnir.TrackerRequest) { r.ID = "a--b" }, gungnir.TrackerErrorInvalid, "the id holds a line break or --"},
		}
		for _, c := range cases {
			req := updateReq(scope, "B-001")
			c.mod(&req)
			ans := Handle(req)
			wantError(t, ans, c.kind, c.msg)
			if c.kind == gungnir.TrackerErrorUnknownState && !reflect.DeepEqual(ans.Error.States, stageNames()) {
				t.Fatalf("%s: states = %v", c.name, ans.Error.States)
			}
			if readBack(t, scope) != before {
				t.Fatalf("%s changed the file", c.name)
			}
		}
	})
	t.Run("only a key changes nothing", func(t *testing.T) {
		scope := handwritten(t)
		path := filepath.Join(scope, "backlog.md")
		if err := os.Chmod(scope, 0o500); err != nil { //nolint:gosec // a folder, so that a write would fail
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(scope, 0o700) }() //nolint:gosec // temporary folder
		ans := Handle(updateReq(scope, "B-001"))
		if ans.Error != nil || ans.Item != nil {
			t.Fatalf("answer = %+v", ans)
		}
		data, _ := os.ReadFile(path) //nolint:gosec // test file
		if string(data) != readHandwritten(t) {
			t.Fatal("file changed")
		}
	})
}

func readHandwritten(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/handwritten.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
