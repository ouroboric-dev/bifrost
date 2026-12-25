// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
	"github.com/ouroboric-dev/gungnir/schema"
)

func doList(url string, states, mapped []string) gungnir.TrackerAnswer {
	return Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpList, States: states, MappedStates: mapped,
		Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: url},
	}, "")
}

func listFake(n int, mod func(i int, is *fakegithub.Issue)) *fakegithub.Fake {
	f := fakegithub.New()
	f.AddRepo("acme", "shop", nil)
	for i := 1; i <= n; i++ {
		is := fakegithub.Issue{Number: i, NodeID: "n", Title: "t", State: "open", HTMLURL: "https://example.test/x"}
		if mod != nil {
			mod(i, &is)
		}
		f.AddIssue("acme", "shop", is)
	}
	return f
}

func TestList(t *testing.T) {
	mapped := []string{"open", "ygg:ready", "closed:completed"}
	open := []string{"open"}

	t.Run("every page, no pull request, left out counted", func(t *testing.T) {
		f := listFake(250, func(i int, is *fakegithub.Issue) {
			switch {
			case i%10 == 0:
				is.State = "closed"
			case i == 1:
				is.Labels = []string{"ygg:ready", "ygg:ready2"}
			case i%7 == 0:
				is.PullRequest = true
			}
		})
		defer f.Close()
		ans := doList(f.URL(), open, []string{"open", "ygg:ready", "ygg:ready2"})
		if ans.Error != nil {
			t.Fatalf("got %+v", ans.Error)
		}
		want := 0
		for i := 1; i <= 250; i++ {
			if i%10 != 0 && i != 1 && i%7 != 0 {
				want++
			}
		}
		if len(ans.Items) != want || ans.LeftOut != 1 {
			t.Errorf("got %d items, left_out %d; want %d, 1", len(ans.Items), ans.LeftOut, want)
		}
		if len(f.Requests()) != 3 {
			t.Errorf("got %d requests, want 3", len(f.Requests()))
		}
		if ans.Items[0].Key != "acme/shop#250" && ans.Items[0].Key != "acme/shop#249" {
			t.Errorf("first key %q", ans.Items[0].Key)
		}
	})

	t.Run("empty result is []", func(t *testing.T) {
		f := listFake(3, nil)
		defer f.Close()
		ans := doList(f.URL(), []string{"ygg:ready"}, mapped)
		b, err := Encode(ans)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil || string(m["items"]) != "[]" {
			t.Errorf("got %s", b)
		}
		if _, ok := m["left_out"]; ok {
			t.Errorf("left_out written: %s", b)
		}
	})

	t.Run("a failing page fails the list", func(t *testing.T) {
		f := listFake(250, nil)
		defer f.Close()
		f.FailPage(2)
		ans := doList(f.URL(), open, mapped)
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable || len(ans.Items) != 0 {
			t.Errorf("got %+v", ans)
		}
	})

	t.Run("a next link to another host is not followed", func(t *testing.T) {
		var hits atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
		}))
		defer other.Close()
		f := listFake(250, nil)
		defer f.Close()
		f.SetNextBase(other.URL)
		ans := doList(f.URL(), open, mapped)
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable ||
			ans.Error.Message != "the next page is on another host" || len(ans.Items) != 0 {
			t.Errorf("got %+v", ans)
		}
		if hits.Load() != 0 {
			t.Errorf("other host saw %d requests", hits.Load())
		}
	})

	t.Run("without mapped_states is invalid", func(t *testing.T) {
		f := listFake(1, nil)
		defer f.Close()
		ans := doList(f.URL(), open, nil)
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid {
			t.Errorf("got %+v", ans)
		}
	})
}

// An error answer holds no left_out: the protocol refuses one that does, and ygg then loses the error.
func TestListThatFailsHoldsNoLeftOut(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`{"not":"a list"}`))
			return
		}
		w.Header().Set("Link", "<"+srv.URL+r.URL.Path+"?page=2>; rel=\"next\"")
		_, _ = w.Write([]byte(`[{"number":1,"node_id":"n","title":"t","state":"open","html_url":"https://example.test/1",` +
			`"labels":[{"name":"ygg:ready"},{"name":"ygg:ready2"}]}]`))
	}))
	defer srv.Close()
	ans := doList(srv.URL, []string{"open"}, []string{"open", "ygg:ready", "ygg:ready2"})
	if ans.Error == nil || ans.LeftOut != 0 {
		t.Errorf("error %+v, left_out %d", ans.Error, ans.LeftOut)
	}
	b, err := Encode(ans)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.ValidateTrackerAnswer(b); err != nil {
		t.Errorf("%s: %v", b, err)
	}
}
