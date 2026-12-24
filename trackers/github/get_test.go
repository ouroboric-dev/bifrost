// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

func doGet(url, scope, key string, mapped []string) gungnir.TrackerAnswer {
	return Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpGet, Key: key, MappedStates: mapped,
		Target: &gungnir.TrackerTarget{Scope: scope, URL: url},
	}, "")
}

func str(s string) *string { return &s }

func TestGet(t *testing.T) {
	f := fakegithub.New()
	defer f.Close()
	f.AddRepo("acme", "shop", nil)
	base := fakegithub.Issue{State: "open", HTMLURL: "https://example.test/x"}
	add := func(n int, mod func(*fakegithub.Issue)) {
		is := base
		is.Number, is.NodeID, is.Title = n, "node"+strings.Repeat("x", n), "title"
		mod(&is)
		f.AddIssue("acme", "shop", is)
	}
	add(12, func(i *fakegithub.Issue) {
		i.Labels = []string{"ygg:ready", "bug"}
		i.Body = str("hello\n\n<!-- ygg-add-id=ab12 -->")
		i.HTMLURL = "https://example.test/acme/shop/issues/12"
	})
	add(13, func(i *fakegithub.Issue) { i.Labels = []string{"ygg:active", "bug"} })
	add(14, func(i *fakegithub.Issue) { i.Labels = []string{"ygg:ready", "ygg:active", "bug"} })
	add(15, func(i *fakegithub.Issue) { i.Labels = []string{"ygg:ready"}; i.State = "closed" })
	add(16, func(i *fakegithub.Issue) { i.State, i.StateReason = "closed", "completed" })
	add(17, func(i *fakegithub.Issue) { i.State, i.StateReason = "closed", "not_planned" })
	add(18, func(i *fakegithub.Issue) { i.PullRequest = true })
	add(19, func(i *fakegithub.Issue) { i.Labels = []string{"ygg:ready", "ygg:ready2"} })
	mapped := []string{"open", "ygg:ready", "closed:completed"}

	ans := doGet(f.URL(), "acme/shop", "acme/shop#12", mapped)
	if ans.Error != nil || ans.Item == nil {
		t.Fatalf("got %+v", ans)
	}
	want := gungnir.TrackerWireItem{
		Key: "acme/shop#12", Ref: "nodexxxxxxxxxxxx", Title: "title", Body: "hello", State: "ygg:ready",
		URL: "https://example.test/acme/shop/issues/12", Labels: []string{"bug"},
	}
	if !reflect.DeepEqual(*ans.Item, want) {
		t.Errorf("got %+v, want %+v", *ans.Item, want)
	}

	ans = doGet(f.URL(), "acme/shop", "ACME/Shop#13", mapped)
	if ans.Error != nil || ans.Item.State != "open" || !reflect.DeepEqual(ans.Item.Labels, []string{"ygg:active", "bug"}) ||
		ans.Item.Key != "acme/shop#13" || ans.Item.Body != "" {
		t.Errorf("got %+v %+v", ans, ans.Item)
	}

	for key, state := range map[string]string{"acme/shop#15": "closed:completed", "acme/shop#16": "closed:completed", "acme/shop#17": "closed:not_planned"} {
		ans = doGet(f.URL(), "acme/shop", key, mapped)
		if ans.Error != nil || ans.Item.State != state {
			t.Errorf("%s: got %+v", key, ans)
		}
	}
	if ans := doGet(f.URL(), "acme/shop", "acme/shop#15", mapped); !reflect.DeepEqual(ans.Item.Labels, []string(nil)) {
		t.Errorf("labels %v", ans.Item.Labels)
	}

	ans = doGet(f.URL(), "acme/shop", "acme/shop#14", append([]string{"ygg:active"}, mapped...))
	if kindOfAnswer(ans) != gungnir.TrackerErrorInvalid || !strings.Contains(ans.Error.Message, "ygg:ready") {
		t.Errorf("two state labels: %+v", ans)
	}

	for key, kind := range map[string]gungnir.TrackerErrorKind{
		"acme/shop#18": gungnir.TrackerErrorNotFound, "acme/shop#99": gungnir.TrackerErrorNotFound,
		"other/repo#3": gungnir.TrackerErrorInvalid, "acme/shop#": gungnir.TrackerErrorInvalid,
		"acme/shop#0": gungnir.TrackerErrorInvalid, "acme/shop#-1": gungnir.TrackerErrorInvalid,
		"acme/shop#12345678901": gungnir.TrackerErrorInvalid, "acme/shop": gungnir.TrackerErrorInvalid,
		"acme/shop#1x": gungnir.TrackerErrorInvalid, "": gungnir.TrackerErrorInvalid,
	} {
		if got := kindOfAnswer(doGet(f.URL(), "acme/shop", key, mapped)); got != kind {
			t.Errorf("key %q: kind %q, want %q", key, got, kind)
		}
	}

	before := len(f.Requests())
	for _, m := range [][]string{nil, {}} {
		ans = doGet(f.URL(), "acme/shop", "acme/shop#12", m)
		if kindOfAnswer(ans) != gungnir.TrackerErrorInvalid || !strings.Contains(ans.Error.Message, "B-575") {
			t.Errorf("no mapped_states: %+v", ans)
		}
	}
	if len(f.Requests()) != before {
		t.Errorf("requests were sent without mapped_states")
	}
}

func TestStripMarker(t *testing.T) {
	for in, want := range map[string]string{
		"a\n\n<!-- ygg-add-id=ab12 -->":       "a",
		"<!-- ygg-add-id= -->":                "",
		"a\n<!-- ygg-add-id=ab12 -->":         "a\n<!-- ygg-add-id=ab12 -->",
		"<!-- ygg-add-id=ab12 -->\n\nb":       "<!-- ygg-add-id=ab12 -->\n\nb",
		"a\n\n<!-- ygg-add-id=ab12 -->\nmore": "a\n\n<!-- ygg-add-id=ab12 -->\nmore",
		"a\n\n<!-- ygg-add-id=XY -->":         "a\n\n<!-- ygg-add-id=XY -->",
	} {
		if got := stripMarker(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// GitHub has one label for every letter case of a name, spelled as it was first: a state label that a person made as
// YGG:Ready is the state ygg:ready (the trial of 2026-12-24).
func TestAStateLabelInOtherLettersIsTheState(t *testing.T) {
	labelled := func(labels ...string) *fakegithub.Fake {
		return updateFake(t, fakegithub.Issue{NodeID: "n5", Title: "T", State: "open", Labels: labels})
	}
	mapped := []string{"open", "ygg:ready", "ygg:active"}
	state := func(f *fakegithub.Fake) gungnir.TrackerWireItem {
		t.Helper()
		ans := doGet(f.URL(), "acme/shop", "acme/shop#5", mapped)
		if ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		return *ans.Item
	}
	move := func(f *fakegithub.Fake, to, expected string) *gungnir.TrackerError {
		return updateWith(f, func(r *gungnir.TrackerRequest) {
			r.Key, r.State, r.Expected, r.MappedStates = "acme/shop#5", to, expected, mapped
		}).Error
	}

	f := labelled("bug", "YGG:Ready")
	if got := state(f); got.State != "ygg:ready" || !slices.Equal(got.Labels, []string{"bug"}) {
		t.Errorf("get: %+v", got)
	}
	if ans := doList(f.URL(), []string{"ygg:ready"}, mapped); len(ans.Items) != 1 {
		t.Errorf("list: %+v", ans)
	}
	if err := move(f, "ygg:ready", ""); err != nil || patches(f) != 0 {
		t.Errorf("to the state it has: %v, %d patches", err, patches(f))
	}
	if err := move(f, "ygg:active", "ygg:ready"); err != nil || state(f).State != "ygg:active" {
		t.Errorf("to another state: %v, %+v", err, state(f))
	}
	if err := move(f, "ygg:ready", ""); err != nil || state(f).State != "ygg:ready" || !slices.Equal(state(f).Labels, []string{"bug"}) {
		t.Errorf("back to the label in other letters: %v, %+v", err, state(f))
	}
	if err := move(f, "open", ""); err != nil || state(f).State != "open" {
		t.Errorf("to open: %v, %+v", err, state(f))
	}

	// A label that only looks like a word of GitHub's own state is no state.
	if got := state(labelled("Open")); got.State != "open" || !slices.Equal(got.Labels, []string{"Open"}) {
		t.Errorf("a label Open: %+v", got)
	}
}
