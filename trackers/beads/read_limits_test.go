// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ouroboric-dev/gungnir"
)

// A state folder that cannot be used tells a read nothing of the copy, and the read says so.
func TestAReadWithoutAStateFolderSaysWhatIsNotKnown(t *testing.T) {
	w := readWorld(t)
	dir := w.stateDir(t)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	tell(t, filepath.Dir(dir), filepath.Base(dir), "")
	ans := w.ask(t, listAll)
	wantTexts(t, ans, "the state folder cannot be used: ~"+dir[len(w.home):]+" is not a folder"+
		"; when the copy was last pulled, and whether a change is unsent, is not known", "", "")
}

// The record's time goes out in UTC, whatever zone it was written in.
func TestTheTimeOfTheCopyIsInUTC(t *testing.T) {
	w := readWorld(t)
	tell(t, w.stateDir(t), "last-pull", "2030-01-01T13:58:00+02:00\n")
	wantTexts(t, w.ask(t, listAll), "", "2030-01-01T11:58:00Z", "")
}

// bd of the host may start programs of its own. One that goes on after the cut-off could push when the lock is free.
func TestACutOffEndsAllThatTheHostsBdStarted(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.pull = 500 * time.Millisecond
	dir := t.TempDir()
	late := filepath.Join(dir, "late")
	script := "#!/bin/sh\ncase \"$*\" in\n'dolt pull') (/bin/sleep 2; echo x >'" + late + "') & /bin/sleep 20 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "bd"), []byte(script), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	_, _, scope := places(t)
	w := &syncWorld{dir: dir, scope: scope, in: map[string]string{"sync": "yes"}}
	if ans := w.ask(t, moveReq("", "closed")); ans.Error == nil || !strings.Contains(ans.Error.Message, "did not end in time") {
		t.Fatalf("got %+v", ans.Error)
	}
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(late); err == nil {
		t.Error("a program that bd started went on")
	}
}

func TestAReadSyncsWithTheLockHeld(t *testing.T) {
	w := readWorld(t)
	dir := w.stateDir(t)
	w.pulled(t, time.Hour)
	tell(t, dir, "not-sent", "")
	w.db(t, func(db *fakeDB) { db.Pull.Wait, db.Push.Wait = "600ms", "600ms" })
	seen := map[string]bool{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, word := range []string{"pull", "push"} {
			if !w.ran(t, word) {
				return
			}
			f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
			if err != nil {
				t.Error(err)
				return
			}
			seen[word] = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil //nolint:gosec // a descriptor
			_ = f.Close()
		}
	}()
	wantTexts(t, w.ask(t, listAll), "", "", "")
	<-done
	if !seen["pull"] || !seen["push"] {
		t.Errorf("held alone during %v", seen)
	}
}

// A record that cannot be read is no record of a pull.
func TestARecordThatCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of any mode; TestTheAgeOfTheCopy has the records that hold no time")
	}
	w := readWorld(t)
	w.pulled(t, time.Minute)
	if err := os.Chmod(filepath.Join(w.stateDir(t), "last-pull"), 0); err != nil {
		t.Fatal(err)
	}
	wantTexts(t, w.ask(t, listAll), "", "", "")
	if !slices.Contains(w.steps(t), "sync: dolt pull") {
		t.Errorf("no pull: %q", w.steps(t))
	}
}

// A change that is refused before its pull says why the earlier one is not sent.
func TestWhyAnEarlierChangeIsStillUnsent(t *testing.T) {
	t.Run("the lock is taken", func(t *testing.T) {
		w := newSyncWorld(t)
		limits.lock = 200 * time.Millisecond
		tell(t, w.stateDir(t), "not-sent", "")
		f, err := os.OpenFile(filepath.Join(w.stateDir(t), "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor
			t.Fatal(err)
		}
		if ans := w.ask(t, moveReq("", "closed")); ans.NotSent != "another command of the tracker is still running"+earlierUnsent {
			t.Errorf("not sent %q", ans.NotSent)
		}
	})
	t.Run("too little time is left", func(t *testing.T) {
		w := newSyncWorld(t)
		tell(t, w.stateDir(t), "not-sent", "")
		base := noon
		now = func() time.Time {
			for _, c := range readCallsIfAny(t, w.scope) {
				if slices.Equal(c.Args, []string{"dolt", "pull"}) {
					return base.Add(26 * time.Second)
				}
			}
			return base
		}
		if ans := w.ask(t, moveReq("", "closed")); ans.NotSent != "too little time was left to send it"+earlierUnsent {
			t.Errorf("not sent %q", ans.NotSent)
		}
	})
}

// bd's own word that it is complete does not count when bd ends with an error.
func TestAnErrorThatSaysComplete(t *testing.T) {
	w := newSyncWorld(t)
	w.db(t, func(db *fakeDB) { db.Pull = fakeStep{Code: 1, Say: "Pull complete."} })
	wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable, "the pull failed: Pull complete."+nothing)
	w.db(t, func(db *fakeDB) { db.Pull, db.Push = fakeStep{}, fakeStep{Code: 1, Say: "Push complete."} })
	if ans := w.ask(t, moveReq("", "closed")); ans.NotSent != "the push failed: Push complete."+unsent || !w.marked(t) {
		t.Errorf("not sent %q, files %v", ans.NotSent, w.files(t))
	}
}

func TestAListOfRemotesThatCannotBeRead(t *testing.T) {
	w := readWorld(t)
	tell(t, w.dir, "on", "remote")
	tell(t, w.dir, "after-run", "garble")
	const why = "bd dolt remote list answered output this adapter cannot read"
	wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable, why+nothing)
	at := w.pulled(t, time.Hour)
	wantTexts(t, w.ask(t, listAll), why+"; the copy was last pulled "+at, "", "")
	if slices.Contains(w.steps(t), "sync: dolt pull") {
		t.Errorf("pulled: %q", w.steps(t))
	}
}

// A container of a pull or a push that cannot be removed is named, since it has the agent's socket.
func TestASyncContainerThatIsLeftIsNamed(t *testing.T) {
	for _, step := range []string{"pull", "push"} {
		t.Run(step, func(t *testing.T) {
			w := newSyncWorld(t)
			limits.remove = 300 * time.Millisecond
			tell(t, w.dir, "on", step)
			tell(t, w.dir, "after-run", "kill")
			tell(t, w.dir, "wait-rm", "20s")
			ans := w.ask(t, moveReq("", "closed"))
			said := ans.NotSent
			if step == "pull" {
				if ans.Error == nil {
					t.Fatal("no error")
				}
				said = ans.Error.Message
			}
			if !strings.Contains(said, "; the container bifrost-beads-bd-") || !strings.Contains(said, " could not be removed") {
				t.Errorf("got %q", said)
			}
		})
	}
}
