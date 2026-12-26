// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckAgent(t *testing.T) {
	const other = "256 SHA256:ZZZZ another (ED25519)\n"
	s := settings{socket: "/run/test/agent.sock", fingerprint: testFingerprint}
	for name, tc := range map[string]struct {
		keys, want string
	}{
		"no agent":            {"-", "the SSH agent is not running"},
		"no key":              {"", "the SSH agent holds no key"},
		"the key":             {theKey, ""},
		"another key":         {other, "the SSH agent holds another key than the one the settings name"},
		"the key and another": {theKey + other, "the SSH agent holds another key than the one the settings name"},
		"the print in a comment": {
			"256 SHA256:ZZZZ " + testFingerprint + " (ED25519)\n",
			"the SSH agent holds another key than the one the settings name",
		},
		"a hang": {"hang", "the SSH agent is not running"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "ssh-add"), []byte(fakeSSHAdd), 0o700); err != nil { //nolint:gosec // a test script must be executable
				t.Fatal(err)
			}
			switch tc.keys {
			case "-":
			case "hang":
				tell(t, dir, "wait-ssh-add", "20")
			default:
				tell(t, dir, "keys", tc.keys)
			}
			t.Setenv("PATH", dir)
			t.Setenv("SSH_AUTH_SOCK", "/the/operators/agent")
			t.Setenv("YGG_TRACKER_TOKEN", "not-a-real-token-1234")
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			start := time.Now()
			err := checkAgent(ctx, s)
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("took %s", d)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "ssh-add-calls")) //nolint:gosec // the test's folder
			if err != nil {
				t.Fatal(err)
			}
			if string(calls) != "-l sock=/run/test/agent.sock token=none\n" {
				t.Errorf("ssh-add was called with %q", calls)
			}
		})
	}
	t.Run("no ssh-add", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if err := checkAgent(context.Background(), s); err == nil || !strings.Contains(err.Error(), "ssh-add was not found on PATH") {
			t.Errorf("got %v", err)
		}
	})
}
