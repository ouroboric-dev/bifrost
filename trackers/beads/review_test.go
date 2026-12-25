// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func TestNoHomeInAStateError(t *testing.T) {
	for name, broken := range map[string]string{
		"the state home is a file": ".local",
		"a folder is a file":       ".local/state/bifrost",
		"the last is a file":       ".local/state/bifrost/beads",
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			path := filepath.Join(w.home, broken)
			mkdir(t, filepath.Dir(path))
			tell(t, filepath.Dir(path), filepath.Base(path), "")
			_, err := openState(w.scope)
			if err == nil || strings.Contains(err.Error(), w.home) || !strings.Contains(err.Error(), "~/.local") {
				t.Errorf("openState: %v", err)
			}
			if _, err := parseSettings(w.scope, w.in); err != nil && strings.Contains(err.Error(), w.home) {
				t.Errorf("parseSettings: %v", err)
			}
		})
	}
}

// A sync that the agent or the remote stops wrote nothing, and says so as a failed pull does.
func TestAnAgentOrARemoteThatStopsSaysNothingWasWritten(t *testing.T) {
	w := newSyncWorld(t)
	tell(t, w.dir, "keys", "")
	wantRefusal(t, w.ask(t, addTwo()), gungnir.TrackerErrorUnreachable, "the SSH agent holds no key"+nothing)
	tell(t, w.dir, "keys", theKey)
	w.db(t, func(db *fakeDB) { db.Remotes = nil })
	wantRefusal(t, w.ask(t, addTwo()), gungnir.TrackerErrorUnreachable, notNamed+nothing)
}

// The text of not_sent says whose change is unsent.
func TestAnEarlierChangeIsNamedAsOne(t *testing.T) {
	const earlier = "; an earlier change is safe on this machine and was not sent yet; the next operation tries again"
	w := newSyncWorld(t)
	tell(t, w.stateDir(t), "not-sent", "")
	w.db(t, func(db *fakeDB) { db.Push = fakeStep{Code: 1, Say: "Error: no"} })
	// A change that is refused before it writes.
	if ans := w.ask(t, moveReq("closed", "open")); ans.NotSent != "the push failed: no"+earlier {
		t.Errorf("not sent %q", ans.NotSent)
	}
	if ans := w.ask(t, moveReq("", "closed")); ans.NotSent != "the push failed: no"+unsent {
		t.Errorf("not sent %q", ans.NotSent)
	}
}

// With run: host too, an error that follows a write says that a change was made.
func TestAHostThatSyncsSaysThatAChangeWasMade(t *testing.T) {
	bd := fakeBD(t)
	t.Setenv("PATH", bd)
	_, _, scope := places(t)
	seedDB(t, scope, fakeDB{Next: 1, RefuseComments: true, Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}}})
	w := &syncWorld{dir: bd, scope: scope, in: map[string]string{"sync": "yes"}}
	ans := w.ask(t, gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "bd-1", State: "closed", Comment: "c", ID: "c1"})
	if ans.Error == nil || !strings.HasSuffix(ans.Error.Message, "; a change was made") {
		t.Errorf("got %+v", ans.Error)
	}
}

func TestScrubNamesNoKeyOrPassword(t *testing.T) {
	for in, want := range map[string]string{
		"ada:hunter2@example.org refused":         "[path] refused",
		"Load key mykey: bad":                     "Load key [path] bad",
		"user@host: Permission denied":            "[path] Permission denied",
		`cannot read key: "id_test"`:              "cannot read key: [path]",
		"Load key id_test: invalid format":        "Load key [path] invalid format",
		"identity file deploy.pem not accessible": "identity file [path] not accessible",
		"no such identity: id_ed25519":            "no such identity: [path]",
		"bad\u202etext\u200bhere":                 "bad text here",
		// What names nothing stays.
		"the key is not accepted (publickey)":   "the key is not accepted (publickey)",
		"could not read the file of the remote": "could not read the file of the remote",
	} {
		if got := scrub(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestTheStateFoldersAreTheOperatorsAlone(t *testing.T) {
	w := newSyncWorld(t)
	dir := w.stateDir(t)
	for _, d := range []string{filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
		if err := os.Chmod(d, 0o777); err != nil { //nolint:gosec // the test widens it
			t.Fatal(err)
		}
	}
	w.stateDir(t)
	for _, d := range []string{filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
		if info, err := os.Stat(d); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, info.Mode(), err)
		}
	}
}

// A mark that is not on the disk can be lost with the power, and then the change is never sent.
func TestTheMarkIsFlushed(t *testing.T) {
	w := newSyncWorld(t)
	old := flush
	t.Cleanup(func() { flush = old })
	var flushed []string
	flush = func(f *os.File) error {
		flushed = append(flushed, filepath.Base(f.Name()))
		return old(f)
	}
	st, err := openState(w.scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.mark(); err != nil || !slices.Equal(flushed, []string{"not-sent", filepath.Base(st.dir)}) {
		t.Errorf("mark: %v, flushed %v", err, flushed)
	}
	flushed = nil
	if err := st.sending(); err != nil || !slices.Equal(flushed, []string{filepath.Base(st.dir)}) {
		t.Errorf("sending: %v, flushed %v", err, flushed)
	}
	flush = func(*os.File) error { return errors.New("no space") }
	wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
		"the mark cannot be made, so bd did not write: no space")
	if db := readDB(t, w.scope); db.Issues[0].Status != "open" {
		t.Errorf("bd wrote: %+v", db.Issues)
	}
}

// What a command that was killed while it wrote a time left behind goes with the next one that holds the lock alone.
func TestALeftTimeFileIsRemoved(t *testing.T) {
	w := newSyncWorld(t)
	dir := w.stateDir(t)
	tell(t, dir, "last-pull-123", "x")
	tell(t, dir, "last-sync-456", "x")
	if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil {
		t.Fatalf("%+v", ans.Error)
	}
	if got := entries(t, dir); !slices.Equal(got, []string{"last-pull", "last-sync", "lock"}) {
		t.Errorf("the state folder holds %v", got)
	}
}

// The lock is held alone from before the pull until the push is made.
func TestTheLockIsHeldAlone(t *testing.T) {
	w := newSyncWorld(t)
	dir := w.stateDir(t)
	w.db(t, func(db *fakeDB) {
		db.Pull.Wait, db.Push.Wait = "600ms", "600ms"
		db.Waits = map[string]string{"update": "600ms"}
	})
	seen := map[string]bool{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, word := range []string{"pull", "update", "push"} {
			if !w.ran(t, word) {
				return
			}
			f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
			if err != nil {
				t.Error(err)
				return
			}
			// Not even a shared lock is to be had.
			seen[word] = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil //nolint:gosec // a descriptor
			_ = f.Close()
		}
	}()
	if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil {
		t.Fatalf("%+v", ans.Error)
	}
	<-done
	if !seen["pull"] || !seen["update"] || !seen["push"] {
		t.Errorf("held alone during %v", seen)
	}
}

// A mark that cannot be made stops the write, and one that cannot be renamed stops the push.
func TestAMarkThatFails(t *testing.T) {
	for name, tc := range map[string]struct {
		during, word string
		breaks       func(dir string) error
	}{
		// A state folder that takes no new file.
		"make": {"show", "show", func(dir string) error { return os.Chmod(dir, 0o500) }}, //nolint:gosec // the test narrows it
		// No file is renamed over a folder.
		"rename": {"update", "update", func(dir string) error { return os.Mkdir(filepath.Join(dir, "sending"), 0o700) }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			dir := w.stateDir(t)
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // as it was
			w.db(t, func(db *fakeDB) { db.Waits = map[string]string{tc.during: "700ms"} })
			done := make(chan struct{})
			go func() {
				defer close(done)
				if w.ran(t, tc.word) {
					if err := tc.breaks(dir); err != nil {
						t.Error(err)
					}
				}
			}()
			ans := w.ask(t, moveReq("", "closed"))
			<-done
			got := w.steps(t)
			if slices.Contains(got, "sync: dolt push") {
				t.Errorf("pushed: %q", got)
			}
			if name == "make" {
				if ans.Error == nil || !strings.HasPrefix(ans.Error.Message, "the mark cannot be made, so bd did not write") ||
					readDB(t, w.scope).Issues[0].Status != "open" {
					t.Errorf("got %+v", ans.Error)
				}
				return
			}
			if ans.Error != nil || !strings.HasPrefix(ans.NotSent, "the push did not start") || !w.marked(t) {
				t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
			}
		})
	}
}
