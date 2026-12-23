// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"net/http"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

func safetyFake(t *testing.T) *fakegithub.Fake {
	t.Helper()
	f := fakegithub.New()
	t.Cleanup(f.Close)
	f.AddRepo("acme", "shop", nil)
	f.AddRepo("acme", "store", nil)
	f.AddIssue("acme", "shop", fakegithub.Issue{Number: 5, NodeID: "n5", Title: "old", State: "open"})
	f.AddIssue("acme", "store", fakegithub.Issue{Number: 5, NodeID: "s5", Title: "moved", State: "open"})
	f.AddIssue("acme", "store", fakegithub.Issue{Number: 9, NodeID: "s9", Title: "other", State: "open"})
	return f
}

func ask(url string, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	req.Version = 1
	req.MappedStates = []string{"open", "ygg:ready"}
	req.Target = &gungnir.TrackerTarget{Scope: "acme/shop", URL: url}
	return Handle(req, "")
}

func TestAWriteIsNeverTurnedIntoARead(t *testing.T) {
	update := gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "acme/shop#5", Title: "new"}
	comment := gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "acme/shop#5", ID: "c1", Comment: "hi"}
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther} {
		for name, c := range map[string]struct {
			path string
			req  gungnir.TrackerRequest
		}{
			"patch": {"/repos/acme/shop/issues/5", update},
			"post":  {"/repos/acme/shop/issues/5/comments", comment},
		} {
			f := safetyFake(t)
			from := c.path
			// the read before the write answers, the write itself is redirected
			f.RedirectWrites(from, f.URL()+"/repos/acme/store/issues/9", status)
			if ans := ask(f.URL(), c.req); ans.Error == nil {
				t.Errorf("%s redirected with %d answers success", name, status)
			}
		}
	}
}

func TestAWriteKeepsItsMethodThrough307(t *testing.T) {
	f := safetyFake(t)
	f.RedirectWrites("/repos/acme/shop/issues/5", f.URL()+"/repos/acme/store/issues/5", http.StatusTemporaryRedirect)
	ans := ask(f.URL(), gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "acme/shop#5", Title: "new"})
	if ans.Error != nil {
		t.Fatalf("got %+v", ans.Error)
	}
	if is, _ := f.Issue("acme", "store", 5); is.Title != "new" {
		t.Errorf("title %q", is.Title)
	}
}

func TestAnIssueOfAnotherRepositoryIsNotFound(t *testing.T) {
	for _, to := range []string{"/repos/acme/store/issues/5", "/repos/acme/shop/issues/6"} {
		for _, req := range []gungnir.TrackerRequest{
			{Op: gungnir.TrackerOpGet, Key: "acme/shop#5"},
			{Op: gungnir.TrackerOpUpdate, Key: "acme/shop#5", Title: "new"},
		} {
			f := safetyFake(t)
			f.AddIssue("acme", "shop", fakegithub.Issue{Number: 6, NodeID: "n6", Title: "six", State: "open"})
			f.RedirectStatus("/repos/acme/shop/issues/5", f.URL()+to, http.StatusMovedPermanently)
			ans := ask(f.URL(), req)
			if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorNotFound || ans.Item != nil {
				t.Errorf("%s redirected to %s: %+v %+v", req.Op, to, ans.Error, ans.Item)
			}
		}
	}
}

func TestARenamedRepositoryStillReads(t *testing.T) {
	f := safetyFake(t)
	f.RedirectStatus("/repos/acme/shop/issues/5", f.URL()+"/repos/acme/store/issues/5", http.StatusMovedPermanently)
	f.RedirectStatus("/repos/acme/shop", f.URL()+"/repos/acme/store", http.StatusMovedPermanently)
	ans := ask(f.URL(), gungnir.TrackerRequest{Op: gungnir.TrackerOpGet, Key: "acme/shop#5"})
	if ans.Error != nil || ans.Item.Ref != "s5" || ans.Item.Key != "acme/shop#5" {
		t.Fatalf("got %+v %+v", ans.Error, ans.Item)
	}
}

func TestPlainHTTPIsForLoopbackOnly(t *testing.T) {
	for _, u := range []string{"http://api.github.com", "http://10.0.0.1", "http://localhost.example.com"} {
		if _, err := baseURL(u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	for _, u := range []string{"http://localhost:8080", "http://127.0.0.1:1", "http://[::1]:1", "https://ghe.example.com"} {
		if _, err := baseURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestASecondaryLimitIsRateLimited(t *testing.T) {
	for _, retryAfter := range []string{"60", ""} {
		f := safetyFake(t)
		f.SetSecondaryLimit(retryAfter)
		ans := ask(f.URL(), gungnir.TrackerRequest{Op: gungnir.TrackerOpGet, Key: "acme/shop#5"})
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorRateLimited {
			t.Errorf("retry-after %q: %+v", retryAfter, ans.Error)
		}
	}
}
