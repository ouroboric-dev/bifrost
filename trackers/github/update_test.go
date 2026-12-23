// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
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
