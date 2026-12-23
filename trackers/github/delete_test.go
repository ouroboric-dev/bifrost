// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"strings"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

func doDelete(url, key string) gungnir.TrackerAnswer {
	return Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpDelete, Key: key, MappedStates: []string{"open"},
		Target: &gungnir.TrackerTarget{Scope: "acme/shop", URL: url},
	}, "")
}

func TestDelete(t *testing.T) {
	f := fakegithub.New()
	defer f.Close()
	f.AddRepo("acme", "shop", nil)
	for n := 1; n <= 3; n++ {
		f.AddIssue("acme", "shop", fakegithub.Issue{Number: n, NodeID: "NODE_" + string(rune('0'+n)), Title: "t", State: "open"})
	}
	f.AddIssue("acme", "shop", fakegithub.Issue{Number: 4, NodeID: "NODE_4", Title: "pr", State: "open", PullRequest: true})
	mapped := []string{"open"}

	// without admin rights nothing is removed
	ans := doDelete(f.URL(), "acme/shop#1")
	if kindOfAnswer(ans) != gungnir.TrackerErrorUnsupported ||
		ans.Error.Message != "deleting an issue needs a token with admin rights on the repository" {
		t.Errorf("no admin: %+v", ans)
	}
	if ans.Version != 1 || ans.Op != gungnir.TrackerOpDelete || ans.Item != nil {
		t.Errorf("no admin: answer %+v", ans)
	}
	if got := doGet(f.URL(), "acme/shop", "acme/shop#1", mapped); got.Error != nil {
		t.Errorf("issue 1 was removed: %+v", got)
	}
	for _, r := range f.Requests() {
		if r.Path == "/graphql" {
			t.Errorf("no admin: the mutation was sent")
		}
	}

	// with admin rights
	f.SetAdmin("acme", "shop", true)
	if ans := doDelete(f.URL(), "acme/shop#1"); ans.Error != nil {
		t.Fatalf("delete: %+v", ans.Error)
	}
	if got := doGet(f.URL(), "acme/shop", "acme/shop#1", mapped); kindOfAnswer(got) != gungnir.TrackerErrorNotFound {
		t.Errorf("get after delete: %+v", got)
	}
	if got := doGet(f.URL(), "acme/shop", "acme/shop#2", mapped); got.Error != nil {
		t.Errorf("issue 2 was removed: %+v", got)
	}
	var sent string
	for _, r := range f.Requests() {
		if r.Path == "/graphql" {
			sent = r.Body
		}
	}
	if !strings.Contains(sent, "deleteIssue") || !strings.Contains(sent, `"id":"NODE_1"`) {
		t.Errorf("mutation %q", sent)
	}

	// gone, a pull request, a bad key
	for key, kind := range map[string]gungnir.TrackerErrorKind{
		"acme/shop#1": gungnir.TrackerErrorNotFound, "acme/shop#99": gungnir.TrackerErrorNotFound,
		"acme/shop#4": gungnir.TrackerErrorNotFound, "other/repo#1": gungnir.TrackerErrorInvalid,
	} {
		if got := kindOfAnswer(doDelete(f.URL(), key)); got != kind {
			t.Errorf("key %q: kind %q, want %q", key, got, kind)
		}
	}
	if _, ok := f.Issue("acme", "shop", 4); !ok {
		t.Errorf("the pull request was removed")
	}
}

func TestGraphQLURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.github.com":            "https://api.github.com/graphql",
		"https://ghe.example/api/v3":        "https://ghe.example/api/graphql",
		"http://127.0.0.1:5000":             "http://127.0.0.1:5000/graphql",
		"https://ghe.example/prefix/api/v3": "https://ghe.example/prefix/api/graphql",
	} {
		if got := graphQLURL(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}
