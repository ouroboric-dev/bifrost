// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

var updateMapped = []string{"open", "ygg:ready", "ygg:active", "closed:completed", "closed:not_planned"}

func doUpdate(url, key, state, expected string) gungnir.TrackerAnswer {
	return Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpUpdate, Key: key, State: state, Expected: expected, MappedStates: updateMapped,
		Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: url},
	}, "")
}

func patches(f *fakegithub.Fake) int {
	n := 0
	for _, r := range f.Requests() {
		if r.Method == "PATCH" {
			n++
		}
	}
	return n
}

func updateFake(t *testing.T, is fakegithub.Issue) *fakegithub.Fake {
	t.Helper()
	f := fakegithub.New()
	t.Cleanup(f.Close)
	f.AddRepo("acme", "shop", nil)
	is.Number = 5
	f.AddIssue("acme", "shop", is)
	return f
}

func read(t *testing.T, f *fakegithub.Fake) (string, string, []string) {
	t.Helper()
	ans := doGet(f.URL(), "acme/shop", "acme/shop#5", updateMapped)
	if ans.Error != nil {
		t.Fatalf("get: %+v", ans.Error)
	}
	return ans.Item.State, "", ans.Item.Labels
}

func rawLabels(f *fakegithub.Fake) []string {
	// A raw read through get with no state labels mapped shows every label.
	ans := Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpGet, Key: "acme/shop#5", MappedStates: []string{"open"},
		Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: f.URL()},
	}, "")
	l := append([]string(nil), ans.Item.Labels...)
	sort.Strings(l)
	return l
}

func TestUpdateState(t *testing.T) {
	t.Run("state label reopens a closed issue", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "closed", Labels: []string{"ygg:active", "bug"}})
		ans := doUpdate(f.URL(), "acme/shop#5", "ygg:ready", "")
		if ans.Error != nil || ans.Item != nil || ans.Version != 1 || ans.Op != gungnir.TrackerOpUpdate {
			t.Fatalf("got %+v", ans)
		}
		if got := rawLabels(f); !reflect.DeepEqual(got, []string{"bug", "ygg:ready"}) {
			t.Errorf("labels %v", got)
		}
		if st, _, _ := read(t, f); st != "ygg:ready" {
			t.Errorf("state %s", st)
		}
	})

	cases := []struct{ state, want string }{
		{"open", "open"}, {"closed:completed", "closed:completed"}, {"closed:not_planned", "closed:not_planned"},
	}
	for _, c := range cases {
		t.Run(c.state+" removes state labels and keeps bug", func(t *testing.T) {
			f := updateFake(t, fakegithub.Issue{State: "open", Labels: []string{"ygg:active", "bug"}})
			if c.state == "open" {
				f = updateFake(t, fakegithub.Issue{State: "closed", StateReason: "completed", Labels: []string{"ygg:ready", "bug"}})
			}
			ans := doUpdate(f.URL(), "acme/shop#5", c.state, "")
			if ans.Error != nil {
				t.Fatalf("got %+v", ans.Error)
			}
			st, _, labels := read(t, f)
			if st != c.want || !reflect.DeepEqual(labels, []string{"bug"}) {
				t.Errorf("state %s labels %v", st, labels)
			}
			if got := rawLabels(f); !reflect.DeepEqual(got, []string{"bug"}) {
				t.Errorf("labels %v", got)
			}
		})
	}

	t.Run("unknown state changes nothing", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Labels: []string{"ygg:active"}})
		ans := doUpdate(f.URL(), "acme/shop#5", "ygg:nope", "")
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnknownState {
			t.Fatalf("got %+v", ans)
		}
		want := []string{"open", "closed:completed", "closed:not_planned", "ygg:ready", "ygg:active"}
		if !reflect.DeepEqual(ans.Error.States, want) {
			t.Errorf("states %v", ans.Error.States)
		}
		if patches(f) != 0 {
			t.Error("patched")
		}
	})

	t.Run("moved changes nothing", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Labels: []string{"bug"}})
		ans := doUpdate(f.URL(), "acme/shop#5", "ygg:active", "ygg:ready")
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorMoved || ans.Error.State != "open" {
			t.Fatalf("got %+v", ans)
		}
		if patches(f) != 0 {
			t.Error("patched")
		}
	})

	t.Run("expected matching goes ahead", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Labels: []string{"ygg:ready"}})
		if ans := doUpdate(f.URL(), "acme/shop#5", "ygg:active", "ygg:ready"); ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		if st, _, _ := read(t, f); st != "ygg:active" {
			t.Errorf("state %s", st)
		}
	})

	t.Run("labels are sent only when they differ", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Labels: []string{"bug"}})
		if ans := doUpdate(f.URL(), "acme/shop#5", "open", ""); ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		if patches(f) != 0 {
			t.Error("patched with nothing to change")
		}
		f2 := updateFake(t, fakegithub.Issue{State: "open", Labels: []string{"bug", "ygg:ready"}})
		_ = doUpdate(f2.URL(), "acme/shop#5", "closed:not_planned", "")
		if n := patches(f2); n != 1 {
			t.Fatalf("%d patches", n)
		}
		for _, r := range f2.Requests() {
			if r.Method == "PATCH" && r.Body != `{"labels":["bug"],"state":"closed","state_reason":"not_planned"}` {
				t.Errorf("body %s", r.Body)
			}
		}
	})

	t.Run("no state changes nothing", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		ans := doUpdate(f.URL(), "acme/shop#5", "", "")
		if ans.Error != nil || len(f.Requests()) != 0 {
			t.Errorf("got %+v, %d requests", ans, len(f.Requests()))
		}
	})

	t.Run("pull request and missing issue are not found", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", PullRequest: true})
		for _, key := range []string{"acme/shop#5", "acme/shop#6"} {
			ans := doUpdate(f.URL(), key, "open", "")
			if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorNotFound {
				t.Errorf("%s: got %+v", key, ans)
			}
		}
	})

	t.Run("bad key is invalid", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		ans := doUpdate(f.URL(), "other/repo#5", "open", "")
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid {
			t.Errorf("got %+v", ans)
		}
	})

	t.Run("refused write answers credential_refused", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "closed", Labels: []string{"bug"}})
		f.SetWriteRefused(true)
		ans := doUpdate(f.URL(), "acme/shop#5", "ygg:ready", "")
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorCredentialRefused {
			t.Fatalf("got %+v", ans)
		}
	})
}

func updateWith(f *fakegithub.Fake, mut func(*gungnir.TrackerRequest)) gungnir.TrackerAnswer {
	req := gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpUpdate, Key: "acme/shop#5", MappedStates: updateMapped,
		Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: f.URL()},
	}
	mut(&req)
	return Handle(req, "")
}

func TestUpdateEditAndComment(t *testing.T) {
	const c1 = "<!-- ygg-comment-id=6331 -->"
	str := func(s string) *string { return &s }
	rawBody := func(f *fakegithub.Fake) string {
		for _, r := range f.Requests() {
			if r.Method == "PATCH" {
				var m map[string]string
				if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
					t.Fatal(err)
				}
				out, _ := json.Marshal(m)
				return string(out)
			}
		}
		return ""
	}

	t.Run("title and body keep the add marker", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Title: "old", Body: str("old text\n\n<!-- ygg-add-id=ab12 -->")})
		ans := updateWith(f, func(r *gungnir.TrackerRequest) { r.Title = "new"; r.Body = str("new text") })
		if ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		if patches(f) != 1 {
			t.Errorf("%d patches", patches(f))
		}
		want := `{"body":"new text\n\n\u003c!-- ygg-add-id=ab12 --\u003e","title":"new"}`
		if got := rawBody(f); got != want {
			t.Errorf("patch %s", got)
		}
		g := doGet(f.URL(), "acme/shop", "acme/shop#5", updateMapped)
		if g.Item.Title != "new" || g.Item.Body != "new text" {
			t.Errorf("item %+v", g.Item)
		}
	})

	t.Run("body without marker gets the empty marker", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Body: str("plain")})
		ans := updateWith(f, func(r *gungnir.TrackerRequest) { r.Body = str("x\n<!-- ygg-add-id=ff -->") })
		if ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		if got, want := rawBody(f), `{"body":"x\n\u003c!-- ygg-add-id=ff --\u003e\n\n\u003c!-- ygg-add-id= --\u003e"}`; got != want {
			t.Errorf("patch %s", got)
		}
	})

	t.Run("empty body is the marker alone", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open", Body: nil})
		_ = updateWith(f, func(r *gungnir.TrackerRequest) { r.Body = str("") })
		if got, want := rawBody(f), `{"body":"\u003c!-- ygg-add-id= --\u003e"}`; got != want {
			t.Errorf("patch %s", got)
		}
	})

	t.Run("comment is written once then edited", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		for _, text := range []string{"first", "second"} {
			ans := updateWith(f, func(r *gungnir.TrackerRequest) { r.ID = "c1"; r.Comment = text })
			if ans.Error != nil {
				t.Fatalf("got %+v", ans.Error)
			}
		}
		want := []string{"second\n\n" + c1}
		if got := f.Comments("acme", "shop", 5); !reflect.DeepEqual(got, want) {
			t.Errorf("comments %q", got)
		}
		// A third identical update writes nothing.
		before := len(f.Requests())
		_ = updateWith(f, func(r *gungnir.TrackerRequest) { r.ID = "c1"; r.Comment = "second" })
		for _, r := range f.Requests()[before:] {
			if r.Method != "GET" {
				t.Errorf("wrote %s %s", r.Method, r.Path)
			}
		}
	})

	t.Run("first comment ends in the marker", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		_ = updateWith(f, func(r *gungnir.TrackerRequest) { r.ID = "c1"; r.Comment = "first" })
		if got := f.Comments("acme", "shop", 5); !reflect.DeepEqual(got, []string{"first\n\n" + c1}) {
			t.Errorf("comments %q", got)
		}
	})

	t.Run("marker inside another comment never selects it", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		other := "quoting " + c1 + " here\n\n<!-- ygg-comment-id=6332 -->"
		f.AddComment("acme", "shop", 5, other)
		_ = updateWith(f, func(r *gungnir.TrackerRequest) { r.ID = "c1"; r.Comment = "mine" })
		want := []string{other, "mine\n\n" + c1}
		if got := f.Comments("acme", "shop", 5); !reflect.DeepEqual(got, want) {
			t.Errorf("comments %q", got)
		}
	})

	t.Run("comment on the second page is edited", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		for i := 0; i < 100; i++ {
			f.AddComment("acme", "shop", 5, "filler")
		}
		f.AddComment("acme", "shop", 5, "old\n\n"+c1)
		ans := updateWith(f, func(r *gungnir.TrackerRequest) { r.ID = "c1"; r.Comment = "new" })
		if ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		got := f.Comments("acme", "shop", 5)
		if len(got) != 101 || got[100] != "new\n\n"+c1 {
			t.Errorf("%d comments, last %q", len(got), got[len(got)-1])
		}
	})

	t.Run("comment without id is invalid and writes nothing", func(t *testing.T) {
		f := updateFake(t, fakegithub.Issue{State: "open"})
		ans := updateWith(f, func(r *gungnir.TrackerRequest) { r.Comment = "x"; r.Title = "t" })
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid {
			t.Fatalf("got %+v", ans)
		}
		for _, r := range f.Requests() {
			if r.Method != "GET" {
				t.Errorf("wrote %s %s", r.Method, r.Path)
			}
		}
		if len(f.Comments("acme", "shop", 5)) != 0 {
			t.Error("comment written")
		}
	})
}
