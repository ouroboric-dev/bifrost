// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

var addMapped = []string{"open", "ygg:ready", "closed:completed", "closed:not_planned"}

func doAdd(url string, mod func(*gungnir.TrackerRequest)) gungnir.TrackerAnswer {
	req := gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpAdd, ID: "a1", Title: "A title", Body: str("The body"),
		Labels: []string{"bug"}, State: "ygg:ready", MappedStates: addMapped,
		Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: url},
	}
	if mod != nil {
		mod(&req)
	}
	return Handle(req, "")
}

func posts(f *fakegithub.Fake) []fakegithub.Request {
	var out []fakegithub.Request
	for _, r := range f.Requests() {
		if r.Method == "POST" {
			out = append(out, r)
		}
	}
	return out
}

type postedBody struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels"`
}

func postedIssue(t *testing.T, f *fakegithub.Fake) postedBody {
	t.Helper()
	var in postedBody
	if err := json.Unmarshal([]byte(posts(f)[0].Body), &in); err != nil {
		t.Fatal(err)
	}
	return in
}

func addFake(t *testing.T) *fakegithub.Fake {
	t.Helper()
	f := fakegithub.New()
	t.Cleanup(f.Close)
	f.AddRepo("acme", "shop", nil)
	return f
}

func TestAdd(t *testing.T) {
	t.Run("opens one issue with labels, state label and marker", func(t *testing.T) {
		f := addFake(t)
		ans := doAdd(f.URL(), nil)
		if ans.Error != nil || ans.Item == nil || ans.Op != gungnir.TrackerOpAdd {
			t.Fatalf("got %+v", ans)
		}
		want := gungnir.TrackerWireItem{
			Key: "acme/shop#1", Ref: "NODE_1", Title: "A title", Body: "The body", State: "ygg:ready",
			URL: f.URL() + "/acme/shop/issues/1", Labels: []string{"bug"},
		}
		if !reflect.DeepEqual(*ans.Item, want) {
			t.Errorf("got %+v, want %+v", *ans.Item, want)
		}
		if n := len(posts(f)); n != 1 {
			t.Fatalf("%d posts", n)
		}
		in := postedIssue(t, f)
		if !reflect.DeepEqual(in.Labels, []string{"bug", "ygg:ready"}) || in.Body != "The body\n\n<!-- ygg-add-id=6131 -->" {
			t.Errorf("payload %+v", in)
		}
	})

	t.Run("an empty body is the marker alone", func(t *testing.T) {
		f := addFake(t)
		ans := doAdd(f.URL(), func(r *gungnir.TrackerRequest) { r.Body = nil })
		if ans.Error != nil || ans.Item.Body != "" {
			t.Fatalf("got %+v", ans)
		}
		if in := postedIssue(t, f); in.Body != "<!-- ygg-add-id=6131 -->" {
			t.Errorf("payload %+v", in)
		}
	})

	t.Run("the same add again opens nothing and answers the first issue, on page 2", func(t *testing.T) {
		f := addFake(t)
		first := doAdd(f.URL(), nil)
		if first.Error != nil {
			t.Fatalf("got %+v", first)
		}
		for n := 2; n <= 151; n++ {
			f.AddIssue("acme", "shop", fakegithub.Issue{Number: n, Title: "x", State: "open"})
		}
		again := doAdd(f.URL(), nil)
		if again.Error != nil || !reflect.DeepEqual(again.Item, first.Item) {
			t.Fatalf("got %+v, want %+v", again, first)
		}
		if n := len(posts(f)); n != 1 {
			t.Errorf("%d posts", n)
		}
	})

	// GitHub's list of issues leaves out for a moment an issue that was just opened (the trial of 2026-12-24).
	t.Run("the same add again finds the issue the list does not hold yet", func(t *testing.T) {
		for name, others := range map[string]func(*fakegithub.Fake){
			"alone": func(f *fakegithub.Fake) { f.SetListLag(1) },
			"before newer pull requests": func(f *fakegithub.Fake) {
				for n := 2; n <= 6; n++ {
					f.AddIssue("acme", "shop", fakegithub.Issue{Number: n, Title: "pr", State: "open", PullRequest: true})
				}
				f.SetListLag(6)
			},
		} {
			f := addFake(t)
			first := doAdd(f.URL(), nil)
			others(f)
			again := doAdd(f.URL(), nil)
			if first.Error != nil || again.Error != nil || !reflect.DeepEqual(again.Item, first.Item) || len(posts(f)) != 1 {
				t.Errorf("%s: got %+v and %d posts, want %+v", name, again, len(posts(f)), first)
			}
		}
	})

	t.Run("the same add again looks past pull requests and gaps the list does not hold yet", func(t *testing.T) {
		f := addFake(t)
		f.AddIssue("acme", "shop", fakegithub.Issue{Number: 1, Title: "old", State: "open"})
		for n := 2; n <= 6; n++ {
			f.AddIssue("acme", "shop", fakegithub.Issue{Number: n, Title: "pr", State: "open", PullRequest: true})
		}
		// 7 and 8 are gone.
		f.AddIssue("acme", "shop", fakegithub.Issue{
			Number: 9, NodeID: "n9", Title: "A title", State: "open", Body: str("x\n\n<!-- ygg-add-id=6131 -->"),
		})
		f.SetListLag(6)
		ans := doAdd(f.URL(), nil)
		if ans.Error != nil || ans.Item.Key != "acme/shop#9" || len(posts(f)) != 0 {
			t.Fatalf("got %+v, %d posts", ans, len(posts(f)))
		}
	})

	// The second trial of 2026-12-24: the issues of the first one, deleted since, lay between the list and the issue.
	t.Run("the same add again looks past deleted issues", func(t *testing.T) {
		f := addFake(t)
		f.SetAdmin("acme", "shop", true)
		f.AddIssue("acme", "shop", fakegithub.Issue{Number: 1, Title: "old", State: "open"})
		for n := 2; n <= 8; n++ {
			f.AddIssue("acme", "shop", fakegithub.Issue{Number: n, NodeID: "n" + strconv.Itoa(n), Title: "x", State: "open"})
			if ans := doDelete(f.URL(), "acme/shop#"+strconv.Itoa(n)); ans.Error != nil {
				t.Fatalf("delete: %+v", ans.Error)
			}
		}
		first := doAdd(f.URL(), nil)
		f.SetListLag(1)
		again := doAdd(f.URL(), nil)
		if first.Error != nil || first.Item.Key != "acme/shop#9" || again.Error != nil || !reflect.DeepEqual(again.Item, first.Item) {
			t.Fatalf("got %+v, want %+v", again, first)
		}
	})

	t.Run("a new add asks for few numbers past the newest", func(t *testing.T) {
		f := addFake(t)
		f.AddIssue("acme", "shop", fakegithub.Issue{Number: 41, Title: "old", State: "open"})
		ans := doAdd(f.URL(), nil)
		if ans.Error != nil || ans.Item.Key != "acme/shop#42" || len(f.Requests()) > 5 {
			t.Fatalf("got %+v, %d requests", ans, len(f.Requests()))
		}
	})

	t.Run("the same add again finds a closed issue and skips a pull request", func(t *testing.T) {
		f := addFake(t)
		f.AddIssue("acme", "shop", fakegithub.Issue{
			Number: 3, Title: "pr", State: "open", PullRequest: true, Body: str("x\n\n<!-- ygg-add-id=6131 -->"),
		})
		f.AddIssue("acme", "shop", fakegithub.Issue{
			Number: 2, NodeID: "n2", Title: "old", State: "closed", StateReason: "completed", Body: str("x\n\n<!-- ygg-add-id=6131 -->"),
		})
		ans := doAdd(f.URL(), nil)
		if ans.Error != nil || ans.Item.Key != "acme/shop#2" || ans.Item.State != "closed:completed" {
			t.Fatalf("got %+v", ans)
		}
		if len(posts(f)) != 0 {
			t.Error("posted")
		}
	})

	t.Run("the same add again closes an issue whose close failed", func(t *testing.T) {
		f := addFake(t)
		f.AddIssue("acme", "shop", fakegithub.Issue{
			Number: 2, NodeID: "n2", Title: "A title", State: "open", Body: str("x\n\n<!-- ygg-add-id=6131 -->"),
		})
		ans := doAdd(f.URL(), func(r *gungnir.TrackerRequest) { r.State = "closed:not_planned" })
		if ans.Error != nil || ans.Item.State != "closed:not_planned" {
			t.Fatalf("got %+v", ans)
		}
		if len(posts(f)) != 0 || patches(f) != 1 {
			t.Errorf("%d posts, %d patches", len(posts(f)), patches(f))
		}
	})

	t.Run("the same add again leaves an issue that has a state label", func(t *testing.T) {
		f := addFake(t)
		f.AddIssue("acme", "shop", fakegithub.Issue{
			Number: 2, NodeID: "n2", Title: "A title", State: "open", Labels: []string{"ygg:ready"},
			Body: str("x\n\n<!-- ygg-add-id=6131 -->"),
		})
		ans := doAdd(f.URL(), func(r *gungnir.TrackerRequest) { r.State = "closed:completed" })
		if ans.Error != nil || ans.Item.State != "ygg:ready" || patches(f) != 0 {
			t.Fatalf("got %+v, %d patches", ans, patches(f))
		}
	})

	t.Run("closed:not_planned closes the issue with its reason", func(t *testing.T) {
		f := addFake(t)
		ans := doAdd(f.URL(), func(r *gungnir.TrackerRequest) { r.State = "closed:not_planned" })
		if ans.Error != nil || ans.Item.State != "closed:not_planned" || !reflect.DeepEqual(ans.Item.Labels, []string{"bug"}) {
			t.Fatalf("got %+v", ans)
		}
		if strings.Contains(posts(f)[0].Body, "closed") || patches(f) != 1 {
			t.Errorf("payload %s, %d patches", posts(f)[0].Body, patches(f))
		}
	})

	t.Run("closed:completed answers completed", func(t *testing.T) {
		f := addFake(t)
		ans := doAdd(f.URL(), func(r *gungnir.TrackerRequest) { r.State = "closed:completed" })
		if ans.Error != nil || ans.Item.State != "closed:completed" {
			t.Fatalf("got %+v", ans)
		}
	})

	t.Run("a marker in the text of another id's issue does not match", func(t *testing.T) {
		f := addFake(t)
		other := doAdd(f.URL(), func(r *gungnir.TrackerRequest) {
			r.ID, r.Body = "b2", str("quotes <!-- ygg-add-id=6131 --> here")
		})
		if other.Error != nil {
			t.Fatalf("got %+v", other)
		}
		ans := doAdd(f.URL(), nil)
		if ans.Error != nil || ans.Item.Key != "acme/shop#2" || len(posts(f)) != 2 {
			t.Fatalf("got %+v", ans)
		}
	})

	refusals := []struct {
		name string
		mod  func(*gungnir.TrackerRequest)
		kind gungnir.TrackerErrorKind
	}{
		{"state word as label", func(r *gungnir.TrackerRequest) { r.Labels = []string{"bug", "ygg:ready"} }, gungnir.TrackerErrorInvalid},
		{"state word as label in other letters", func(r *gungnir.TrackerRequest) { r.Labels = []string{"YGG:Ready"} }, gungnir.TrackerErrorInvalid},
		{"open as label", func(r *gungnir.TrackerRequest) { r.Labels = []string{"open"} }, gungnir.TrackerErrorInvalid},
		{"parent", func(r *gungnir.TrackerRequest) { r.Parent = "acme/shop#1" }, gungnir.TrackerErrorUnsupported},
		{"depends_on", func(r *gungnir.TrackerRequest) { r.DependsOn = []string{"acme/shop#1"} }, gungnir.TrackerErrorUnsupported},
		{"no id", func(r *gungnir.TrackerRequest) { r.ID = "" }, gungnir.TrackerErrorInvalid},
		{"no title", func(r *gungnir.TrackerRequest) { r.Title = "" }, gungnir.TrackerErrorInvalid},
		{"unknown state", func(r *gungnir.TrackerRequest) { r.State = "ygg:nope" }, gungnir.TrackerErrorUnknownState},
	}
	for _, c := range refusals {
		t.Run("refuses "+c.name, func(t *testing.T) {
			f := addFake(t)
			ans := doAdd(f.URL(), c.mod)
			if ans.Error == nil || ans.Error.Kind != c.kind || ans.Item != nil {
				t.Fatalf("got %+v", ans)
			}
			if len(posts(f)) != 0 {
				t.Error("posted")
			}
		})
	}

	t.Run("a refused write is answered", func(t *testing.T) {
		f := addFake(t)
		f.SetWriteRefused(true)
		ans := doAdd(f.URL(), nil)
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorCredentialRefused {
			t.Fatalf("got %+v", ans)
		}
	})

	t.Run("a failed page stops the add before any write", func(t *testing.T) {
		f := addFake(t)
		f.FailPage(1)
		ans := doAdd(f.URL(), nil)
		if ans.Error == nil || len(posts(f)) != 0 {
			t.Fatalf("got %+v", ans)
		}
	})
}
