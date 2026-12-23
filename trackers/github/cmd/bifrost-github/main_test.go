// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ouroboric-dev/bifrost/trackers/github/internal/fakegithub"
	"github.com/ouroboric-dev/gungnir"
)

const madeUpToken = "made-up-token-0000" //nolint:gosec // a made-up test value

func runWith(t *testing.T, in string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(strings.NewReader(in), &out, &errb)
	return code, out.String(), errb.String()
}

func TestRunDescribe(t *testing.T) {
	f := fakegithub.New()
	defer f.Close()
	f.SetToken(madeUpToken)
	priv := false
	f.AddRepo("acme", "shop", &priv)
	t.Setenv(gungnir.TrackerTokenEnv, madeUpToken)
	code, out, errb := runWith(t, fmt.Sprintf(`{"version":1,"op":"describe","target":{"scope":"acme/shop","url":%q}}`, f.URL()))
	if code != 0 || errb != "" || !strings.HasSuffix(out, "\n") {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errb)
	}
	var ans gungnir.TrackerAnswer
	if err := json.Unmarshal([]byte(out), &ans); err != nil || ans.Tracker != "github" || ans.Public != "yes" {
		t.Errorf("answer %q: %v", out, err)
	}
}

func TestRunBadRequest(t *testing.T) {
	for _, in := range []string{"", "[]", "{", `{"version":1} {}`, `{"version":1}x`} {
		code, out, errb := runWith(t, in)
		if code != 1 || out != "" || !strings.HasPrefix(errb, "bifrost-github: ") || strings.Count(errb, "\n") != 1 {
			t.Errorf("%q: code %d, out %q, stderr %q", in, code, out, errb)
		}
	}
	big := `{"version":1,"op":"describe","title":"` + strings.Repeat("a", 17<<20) + `"}`
	if code, _, _ := runWith(t, big); code != 1 {
		t.Errorf("oversize request: code %d", code)
	}
}

func TestRunOperationErrorExitsZero(t *testing.T) {
	code, out, _ := runWith(t, `{"version":1,"op":"describe"}`)
	if code != 0 || !strings.Contains(out, `"kind":"invalid"`) {
		t.Errorf("code %d, out %q", code, out)
	}
}

func TestRunRedirectLeaksNoToken(t *testing.T) {
	other := fakegithub.New()
	defer other.Close()
	f := fakegithub.New()
	defer f.Close()
	f.Redirect("/repos/acme/shop", other.URL()+"/repos/acme/shop")
	t.Setenv(gungnir.TrackerTokenEnv, madeUpToken)
	code, out, errb := runWith(t, fmt.Sprintf(`{"version":1,"op":"describe","target":{"scope":"acme/shop","url":%q}}`, f.URL()))
	if code != 0 || len(other.Requests()) != 0 {
		t.Errorf("code %d, other host got %d requests", code, len(other.Requests()))
	}
	if strings.Contains(out, madeUpToken) || strings.Contains(errb, madeUpToken) {
		t.Errorf("token leaked: %q %q", out, errb)
	}
	if !strings.Contains(out, `"kind":"unreachable"`) {
		t.Errorf("out %q", out)
	}
}
