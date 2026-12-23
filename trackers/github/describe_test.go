// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

const madeUpToken = "made-up-token-0000" //nolint:gosec // a made-up test value

func ptr(b bool) *bool { return &b }

func doDescribe(url, scope, token string, mapped []string) gungnir.TrackerAnswer {
	return Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpDescribe, MappedStates: mapped,
		Target: &gungnir.TrackerTarget{Scope: scope, URL: url},
	}, token)
}

func kindOfAnswer(a gungnir.TrackerAnswer) gungnir.TrackerErrorKind {
	if a.Error == nil {
		return ""
	}
	return a.Error.Kind
}

func TestDescribe(t *testing.T) {
	f := fakegithub.New()
	defer f.Close()
	f.SetToken(madeUpToken)
	f.AddRepo("acme", "shop", ptr(true))
	f.AddRepo("acme", "open", ptr(false))
	f.AddRepo("acme", "bare", nil)

	for _, mapped := range [][]string{nil, {"open", "closed"}} {
		ans := doDescribe(f.URL(), "acme/shop", madeUpToken, mapped)
		if ans.Error != nil {
			t.Fatalf("error %v", ans.Error)
		}
		if ans.Version != 1 || ans.Op != gungnir.TrackerOpDescribe || ans.Tracker != "github" ||
			!reflect.DeepEqual(ans.Versions, []int{1}) || !reflect.DeepEqual(ans.Fields, []string{"url", "labels"}) ||
			ans.Can == nil || *ans.Can != (gungnir.TrackerCan{Comment: true, Edit: true, State: true, Add: true, Delete: true}) {
			t.Errorf("mapped %v: got %+v", mapped, ans)
		}
	}

	for repo, want := range map[string]string{"shop": "no", "open": "yes", "bare": "unknown"} {
		if got := doDescribe(f.URL(), "acme/"+repo, madeUpToken, nil).Public; got != want {
			t.Errorf("%s: public %q, want %q", repo, got, want)
		}
	}

	if got := kindOfAnswer(doDescribe(f.URL(), "acme/shop", "made-up-wrong", nil)); got != gungnir.TrackerErrorCredentialRefused {
		t.Errorf("wrong token: %q", got)
	}
	if got := kindOfAnswer(doDescribe(f.URL(), "acme/none", madeUpToken, nil)); got != gungnir.TrackerErrorNotFound {
		t.Errorf("missing repo: %q", got)
	}
	f.SetRateLimited(true)
	if got := kindOfAnswer(doDescribe(f.URL(), "acme/shop", madeUpToken, nil)); got != gungnir.TrackerErrorRateLimited {
		t.Errorf("rate limit: %q", got)
	}
	f.SetRateLimited(false)

	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	if got := kindOfAnswer(doDescribe(url, "acme/shop", madeUpToken, nil)); got != gungnir.TrackerErrorUnreachable {
		t.Errorf("no server: %q", got)
	}

	last := f.Requests()[0]
	if last.Method != http.MethodGet || last.Path != "/repos/acme/shop" ||
		last.Header.Get("Accept") != "application/vnd.github+json" ||
		last.Header.Get("X-GitHub-Api-Version") != "2022-11-28" ||
		last.Header.Get("Authorization") != "Bearer "+madeUpToken {
		t.Errorf("request %+v", last)
	}
}

func TestDescribeNoToken(t *testing.T) {
	f := fakegithub.New()
	defer f.Close()
	f.AddRepo("acme", "shop", ptr(false))
	if ans := doDescribe(f.URL(), "acme/shop", "", nil); ans.Public != "yes" {
		t.Errorf("got %+v", ans)
	}
	if _, ok := f.Requests()[0].Header["Authorization"]; ok {
		t.Error("an Authorization header was sent without a token")
	}
}

func TestDescribeScope(t *testing.T) {
	for _, scope := range []string{"", "acme", "acme/shop/x", "/shop", "acme/", "ac me/shop", "acme/sh?op", "../..", "./x", "acme/.", "acme/..", strings.Repeat("a", 101) + "/x"} {
		ans := doDescribe("http://127.0.0.1:1", scope, "", nil)
		if kindOfAnswer(ans) != gungnir.TrackerErrorInvalid || ans.Error.Message != "scope must be owner/repo" {
			t.Errorf("scope %q: %+v", scope, ans.Error)
		}
	}
	ans := Handle(gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpDescribe}, "")
	if kindOfAnswer(ans) != gungnir.TrackerErrorInvalid {
		t.Errorf("no target: %+v", ans.Error)
	}
}

func TestDescribeBadURL(t *testing.T) {
	for _, u := range []string{"ftp://x.example", "api.github.com", "http://", "https://u:p@x.example", "https://x.example?a=b", "https://x.example#f", "/api/v3"} {
		if got := kindOfAnswer(doDescribe(u, "acme/shop", "", nil)); got != gungnir.TrackerErrorInvalid {
			t.Errorf("url %q: %q", u, got)
		}
	}
}

func TestBaseURL(t *testing.T) {
	got, err := baseURL("")
	if err != nil || got != "https://api.github.com" {
		t.Errorf("default: %q %v", got, err)
	}
	got, err = baseURL("https://ghe.example.com/api/v3/")
	if err != nil || got != "https://ghe.example.com/api/v3" {
		t.Errorf("trailing slash: %q %v", got, err)
	}
}

func TestRedirectToOtherHostIsNotFollowed(t *testing.T) {
	other := fakegithub.New()
	defer other.Close()
	other.SetToken(madeUpToken)
	other.AddRepo("acme", "shop", ptr(false))
	f := fakegithub.New()
	defer f.Close()
	f.Redirect("/repos/acme/shop", other.URL()+"/repos/acme/shop")

	ans := doDescribe(f.URL(), "acme/shop", madeUpToken, nil)
	if kindOfAnswer(ans) != gungnir.TrackerErrorUnreachable {
		t.Errorf("got %+v", ans)
	}
	if n := len(other.Requests()); n != 0 {
		t.Errorf("the other host received %d requests", n)
	}
	out, _ := Encode(ans)
	if strings.Contains(string(out), madeUpToken) {
		t.Errorf("token in answer %s", out)
	}
}

func TestRedirectOnSameHostIsFollowed(t *testing.T) {
	f := fakegithub.New()
	defer f.Close()
	f.SetToken(madeUpToken)
	f.AddRepo("acme", "shop", ptr(false))
	f.Redirect("/repos/acme/old", f.URL()+"/repos/acme/shop")
	if got := doDescribe(f.URL(), "acme/old", madeUpToken, nil).Public; got != "yes" {
		t.Errorf("public %q", got)
	}
}

func TestAtMostFiveRedirectsAreFollowed(t *testing.T) {
	for hops, want := range map[int]string{5: "yes", 6: ""} {
		f := fakegithub.New()
		f.SetToken(madeUpToken)
		f.AddRepo("acme", "shop", ptr(false))
		next := "/repos/acme/shop"
		for n := range hops {
			path := "/repos/acme/hop" + strconv.Itoa(n)
			f.Redirect(path, f.URL()+next)
			next = path
		}
		name := "acme/" + strings.TrimPrefix(next, "/repos/acme/")
		if got := doDescribe(f.URL(), name, madeUpToken, nil).Public; got != want {
			t.Errorf("%d redirects: public %q, want %q", hops, got, want)
		}
		f.Close()
	}
}

func TestKindOf(t *testing.T) {
	for _, c := range []struct {
		status int
		header string
		want   gungnir.TrackerErrorKind
	}{
		{401, "", gungnir.TrackerErrorCredentialRefused},
		{403, "", gungnir.TrackerErrorCredentialRefused},
		{403, "0", gungnir.TrackerErrorRateLimited},
		{429, "", gungnir.TrackerErrorRateLimited},
		{404, "", gungnir.TrackerErrorNotFound},
		{410, "", gungnir.TrackerErrorNotFound},
		{422, "", gungnir.TrackerErrorInvalid},
		{400, "", gungnir.TrackerErrorInvalid},
		{500, "", gungnir.TrackerErrorUnreachable},
		{502, "", gungnir.TrackerErrorUnreachable},
		{307, "", gungnir.TrackerErrorUnreachable},
	} {
		resp := &http.Response{StatusCode: c.status, Header: http.Header{}}
		if c.header != "" {
			resp.Header.Set("x-ratelimit-remaining", c.header)
		}
		if got := kindOf(resp, nil); got != c.want {
			t.Errorf("%d %q: %q, want %q", c.status, c.header, got, c.want)
		}
	}
	if got := kindOf(nil, http.ErrHandlerTimeout); got != gungnir.TrackerErrorUnreachable {
		t.Errorf("network error: %q", got)
	}
}
