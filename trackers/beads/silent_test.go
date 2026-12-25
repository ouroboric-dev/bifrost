// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ouroboric-dev/gungnir"
	"github.com/ouroboric-dev/gungnir/schema"
)

// The protocol refuses an empty message, and ygg then loses the error behind it.
func TestASilentFailureOfBDHasAMessage(t *testing.T) {
	body := "b"
	reqs := []gungnir.TrackerRequest{
		{Op: gungnir.TrackerOpGet, Key: "x-1"},
		{Op: gungnir.TrackerOpList, States: []string{"open"}},
		{Op: gungnir.TrackerOpAdd, ID: "r-1", Title: "t", Body: &body, State: "open"},
		{Op: gungnir.TrackerOpUpdate, Key: "x-1", Title: "t"},
		{Op: gungnir.TrackerOpDelete, Key: "x-1"},
	}
	for name, script := range map[string]string{
		"nothing at all":   "#!/bin/sh\nexit 1\n",
		"an empty error":   "#!/bin/sh\necho '{\"error\":\"  \"}'\nexit 1\n",
		"white space only": "#!/bin/sh\necho >&2\nexit 1\n",
	} {
		t.Run(name, func(t *testing.T) {
			bin, scope := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "bd"), []byte(script), 0o700); err != nil { //nolint:gosec // a test script must be executable
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(scope, ".beads"), 0o750); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			for _, req := range reqs {
				req.Version, req.Target = 1, &gungnir.TrackerTarget{Scope: scope}
				ans := Handle(req)
				if ans.Error == nil || ans.Error.Message != "bd failed and said nothing" {
					t.Errorf("%s: %+v", req.Op, ans.Error)
				}
				b, err := json.Marshal(ans)
				if err != nil {
					t.Fatal(err)
				}
				if err := schema.ValidateTrackerAnswer(b); err != nil {
					t.Errorf("%s: %s: %v", req.Op, b, err)
				}
			}
		})
	}
}
