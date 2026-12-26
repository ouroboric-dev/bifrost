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

// noon is what the clock says in the tests of a read.
var noon = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

// readWorld is a syncWorld whose clock stands at noon.
func readWorld(t *testing.T) *syncWorld {
	t.Helper()
	w := newSyncWorld(t)
	now = func() time.Time { return noon }
	return w
}

// pulled records that the copy was last pulled this long before noon, and returns the record.
func (w *syncWorld) pulled(t *testing.T, ago time.Duration) string {
	t.Helper()
	at := noon.Add(-ago).Format(time.RFC3339)
	tell(t, w.stateDir(t), "last-pull", at+"\n")
	return at
}

// agentAsked says whether ssh-add ran since the last call of it, and forgets that.
func (w *syncWorld) agentAsked(t *testing.T) bool {
	t.Helper()
	err := os.Remove(filepath.Join(w.dir, "ssh-add-calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

var (
	listAll = gungnir.TrackerRequest{Op: gungnir.TrackerOpList}
	getOne  = gungnir.TrackerRequest{Op: gungnir.TrackerOpGet, Key: "bd-1"}
)

// wantTexts compares the three texts of an answer, and wants an answer with no error that holds what was asked for.
func wantTexts(t *testing.T, ans gungnir.TrackerAnswer, stale, asOf, notSent string) {
	t.Helper()
	if ans.Error != nil {
		t.Errorf("error %+v", ans.Error)
	}
	if ans.Item == nil && len(ans.Items) == 0 {
		t.Errorf("the answer holds no item")
	}
	if ans.Stale != stale || ans.AsOf != asOf || ans.NotSent != notSent {
		t.Errorf("stale %q, as_of %q, not_sent %q\nwant %q, %q, %q", ans.Stale, ans.AsOf, ans.NotSent, stale, asOf, notSent)
	}
}

func TestAReadNeedsNoAgent(t *testing.T) {
	w := readWorld(t)
	limits.lock = 300 * time.Millisecond
	for _, req := range []gungnir.TrackerRequest{listAll, getOne} {
		at := w.pulled(t, 2*time.Minute)
		forget(t, w.dir)
		wantTexts(t, w.ask(t, req), "", at, "")
		if w.agentAsked(t) {
			t.Errorf("%s: ssh-add ran", req.Op)
		}
		if got := w.steps(t); len(got) != 1 {
			t.Errorf("%s: containers %q", req.Op, got)
		}
	}

	// stale wants a read with an old copy to answer from it, to say why, and to start no sync container unless the
	// pull was reached.
	stale := func(t *testing.T, why string, steps ...string) {
		t.Helper()
		at := w.pulled(t, 10*time.Minute)
		forget(t, w.dir)
		ans := w.ask(t, listAll)
		wantTexts(t, ans, why+"; the copy was last pulled "+at, "", "")
		wantSteps(t, w.steps(t), append(steps, "plain: --json list")...)
	}
	for name, tc := range map[string]struct{ keys, why string }{
		"no agent":    {"-", "the SSH agent is not running"},
		"no key":      {"", "the SSH agent holds no key"},
		"another key": {"256 SHA256:ZZZZ another (ED25519)\n", "the SSH agent holds another key than the one the settings name"},
		"two keys":    {theKey + "256 SHA256:ZZZZ another (ED25519)\n", "the SSH agent holds another key than the one the settings name"},
	} {
		t.Run(name, func(t *testing.T) {
			defer tell(t, w.dir, "keys", theKey)
			if tc.keys == "-" {
				if err := os.Remove(filepath.Join(w.dir, "keys")); err != nil {
					t.Fatal(err)
				}
			} else {
				tell(t, w.dir, "keys", tc.keys)
			}
			stale(t, tc.why)
		})
	}
	t.Run("the pull fails", func(t *testing.T) {
		w.db(t, func(db *fakeDB) { db.Pull = fakeStep{Code: 1, Say: "Error: the network is unreachable"} })
		defer w.db(t, func(db *fakeDB) { db.Pull = fakeStep{} })
		stale(t, "the pull failed: the network is unreachable", "plain: --json dolt remote list", "sync: dolt pull")
	})
	t.Run("the copies disagree", func(t *testing.T) {
		w.db(t, func(db *fakeDB) { db.Pull = fakeStep{Code: 1, Say: "Error: merge conflict in issues"} })
		defer w.db(t, func(db *fakeDB) { db.Pull = fakeStep{} })
		stale(t, "this machine's copy and the tracker's disagree, so a person must decide: merge conflict in issues",
			"plain: --json dolt remote list", "sync: dolt pull")
	})
	t.Run("another remote", func(t *testing.T) {
		w.db(t, func(db *fakeDB) { db.Remotes = []fakeRemote{{"origin", testRemote + "x"}} })
		defer w.db(t, func(db *fakeDB) { db.Remotes = []fakeRemote{{"origin", testRemote}} })
		stale(t, notNamed, "plain: --json dolt remote list")
	})
	t.Run("the lock is taken", func(t *testing.T) {
		f, err := os.OpenFile(filepath.Join(w.stateDir(t), "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor
			t.Fatal(err)
		}
		stale(t, "another command of the tracker is still running")
	})
}

func TestTheAgeOfTheCopy(t *testing.T) {
	w := readWorld(t)
	record := filepath.Join(w.stateDir(t), "last-pull")
	const unknown = "when the copy was last pulled is not known"
	const gone = "the SSH agent is not running; "
	at := func(ago time.Duration) string { return noon.Add(-ago).Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		record string // "-" for no file
		after  string // the setting pull_after, "" for the default of 5 minutes
		pulls  bool
		when   string // what stale says of the copy when the pull cannot be made
	}{
		"no record":               {"-", "", true, "the copy was never pulled"},
		"not a time":              {"yesterday\n", "", true, unknown},
		"nothing":                 {"", "", true, unknown},
		"an hour in the future":   {at(-time.Hour), "", true, unknown},
		"a second in the future":  {at(-time.Second), "", true, unknown},
		"a second over the limit": {at(5*time.Minute + time.Second), "", true, "the copy was last pulled " + at(5*time.Minute+time.Second)},
		"exactly the limit":       {at(5 * time.Minute), "", false, ""},
		"just pulled":             {at(0), "", false, ""},
		"always, just pulled":     {at(0), "0s", true, "the copy was last pulled " + at(0)},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { delete(w.in, "pull_after"); tell(t, w.dir, "keys", theKey) }()
			if tc.after != "" {
				w.in["pull_after"] = tc.after
			}
			write := func() {
				if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if tc.record != "-" {
					tell(t, filepath.Dir(record), "last-pull", tc.record)
				}
			}
			write()
			forget(t, w.dir)
			ans := w.ask(t, listAll)
			asOf := ""
			if !tc.pulls {
				asOf = tc.record
			}
			wantTexts(t, ans, "", asOf, "")
			if got := slices.Contains(w.steps(t), "sync: dolt pull"); got != tc.pulls {
				t.Errorf("pulled %v: %q", got, w.steps(t))
			}
			if !tc.pulls {
				return
			}
			if err := os.Remove(filepath.Join(w.dir, "keys")); err != nil {
				t.Fatal(err)
			}
			write()
			wantTexts(t, w.ask(t, listAll), gone+tc.when, "", "")
		})
	}

	t.Run("two reads in one second with 0s", func(t *testing.T) {
		w.in["pull_after"] = "0s"
		defer delete(w.in, "pull_after")
		for range 2 {
			forget(t, w.dir)
			wantTexts(t, w.ask(t, getOne), "", "", "")
			if !slices.Contains(w.steps(t), "sync: dolt pull") {
				t.Errorf("no pull: %q", w.steps(t))
			}
		}
	})
}

// kept is what not_sent says after the reason.
const kept = "; an earlier change is safe on this machine and was not sent yet; the next operation tries again"

func TestAReadSendsWhatIsUnsent(t *testing.T) {
	w := readWorld(t)
	const list, pull, push = "plain: --json dolt remote list", "sync: dolt pull", "sync: dolt push"
	for _, mark := range []string{"not-sent", "sending"} {
		for _, age := range []time.Duration{time.Minute, time.Hour} {
			w.pulled(t, age)
			tell(t, w.stateDir(t), mark, "")
			forget(t, w.dir)
			wantTexts(t, w.ask(t, listAll), "", "", "")
			wantSteps(t, w.steps(t), list, pull, push, "plain: --json list")
			if w.marked(t) || !slices.Contains(w.files(t), "last-sync") {
				t.Errorf("%s, %s: files %v", mark, age, w.files(t))
			}
		}
	}

	// stays wants a read that could not send to say so, and the mark to be there still.
	stays := func(t *testing.T, req gungnir.TrackerRequest, stale, asOf, notSent string) {
		t.Helper()
		wantTexts(t, w.ask(t, req), stale, asOf, notSent)
		if !w.marked(t) {
			t.Errorf("no mark is left: %v", w.files(t))
		}
	}
	tell(t, w.stateDir(t), "not-sent", "")
	const stopped = "the SSH agent is not running"
	if err := os.Remove(filepath.Join(w.dir, "keys")); err != nil {
		t.Fatal(err)
	}
	at := w.pulled(t, time.Minute)
	stays(t, listAll, "", at, stopped+kept)
	stays(t, getOne, "", at, stopped+kept)
	at = w.pulled(t, time.Hour)
	stays(t, listAll, stopped+"; the copy was last pulled "+at, "", stopped+kept)

	// An answer with an error holds not_sent, and neither of the other two.
	for _, age := range []time.Duration{time.Minute, time.Hour} {
		w.pulled(t, age)
		ans := w.ask(t, gungnir.TrackerRequest{Op: gungnir.TrackerOpGet, Key: "bd-9"})
		if ans.Error == nil || ans.NotSent != stopped+kept || ans.Stale != "" || ans.AsOf != "" {
			t.Errorf("%+v: stale %q, as_of %q, not_sent %q", ans.Error, ans.Stale, ans.AsOf, ans.NotSent)
		}
	}
	// So does a change that was refused before it wrote.
	for _, req := range []gungnir.TrackerRequest{addTwo(), moveReq("", "closed"), {Op: gungnir.TrackerOpDelete, Key: "bd-1"}} {
		ans := w.ask(t, req)
		wantRefusal(t, ans, gungnir.TrackerErrorUnreachable, stopped+nothing)
		if ans.NotSent != stopped+kept {
			t.Errorf("%s: not_sent %q", req.Op, ans.NotSent)
		}
	}
	tell(t, w.dir, "keys", theKey)

	// The pull is made and the push fails: nothing is said of the copy.
	w.db(t, func(db *fakeDB) { db.Push = fakeStep{Code: 1, Say: "Error: the remote hung up"} })
	w.pulled(t, time.Hour)
	stays(t, listAll, "", "", "the push failed: the remote hung up"+kept)
}

func TestAReadLooksAgain(t *testing.T) {
	for name, marked := range map[string]bool{"the copy was old": false, "there was a mark": true} {
		t.Run(name, func(t *testing.T) {
			w := readWorld(t)
			dir := w.stateDir(t)
			if marked {
				w.pulled(t, time.Minute)
				tell(t, dir, "not-sent", "")
			} else {
				w.pulled(t, time.Hour)
			}
			f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor
				t.Fatal(err)
			}
			// The other command, which holds the lock: it pulls, pushes and lets go.
			at := noon.Format(time.RFC3339)
			other := time.AfterFunc(500*time.Millisecond, func() {
				if err := os.WriteFile(filepath.Join(dir, "last-pull"), []byte(at+"\n"), 0o600); err != nil {
					t.Error(err)
				}
				if err := os.Remove(filepath.Join(dir, "not-sent")); err != nil && marked {
					t.Error(err)
				}
				_ = f.Close()
			})
			defer other.Stop()
			wantTexts(t, w.ask(t, listAll), "", at, "")
			wantSteps(t, w.steps(t), "plain: --json list")
			if w.agentAsked(t) {
				t.Error("ssh-add ran")
			}
		})
	}
}

func TestAHeldMark(t *testing.T) {
	w := readWorld(t)
	const list, pull, push = "plain: --json dolt remote list", "sync: dolt pull", "sync: dolt push"
	const may = "edits may be unsent"
	tell(t, w.stateDir(t), "held", "")
	// held wants held to be there still, and these containers.
	held := func(t *testing.T, steps ...string) {
		t.Helper()
		if !slices.Contains(w.files(t), "held") {
			t.Errorf("files %v", w.files(t))
		}
		wantSteps(t, w.steps(t), steps...)
		forget(t, w.dir)
	}

	at := w.pulled(t, time.Minute)
	wantTexts(t, w.ask(t, listAll), "", at, may)
	held(t, "plain: --json list")

	w.pulled(t, time.Hour)
	wantTexts(t, w.ask(t, listAll), "", "", "")
	held(t, list, pull, push, "plain: --json list")

	w.db(t, func(db *fakeDB) { db.Push = fakeStep{Code: 1, Say: "Error: the remote hung up"} })
	w.pulled(t, time.Hour)
	wantTexts(t, w.ask(t, listAll), "", "", "the push failed: the remote hung up; "+may)
	held(t, list, pull, push, "plain: --json list")
	w.db(t, func(db *fakeDB) { db.Push = fakeStep{} })

	if err := os.Remove(filepath.Join(w.dir, "keys")); err != nil {
		t.Fatal(err)
	}
	const stopped = "the SSH agent is not running"
	at = w.pulled(t, time.Hour)
	wantTexts(t, w.ask(t, listAll), stopped+"; the copy was last pulled "+at, "", stopped+"; "+may)
	held(t, "plain: --json list")
	tell(t, w.dir, "keys", theKey)

	// A change that was refused before it wrote made no push.
	ans := w.ask(t, moveReq("closed", "open"))
	if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorMoved || ans.NotSent != may {
		t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
	}
	held(t, list, pull, "plain: --json show")
	// A change that is written and pushed did follow a sync.
	if ans := w.ask(t, moveReq("open", "closed")); ans.Error != nil || ans.NotSent != "" {
		t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
	}
	held(t, list, pull, "plain: --json show", "plain: --json update", push)
}

func TestTheHostSyncs(t *testing.T) {
	bd := fakeBD(t)
	if err := os.WriteFile(filepath.Join(bd, "ssh-add"), []byte(fakeSSHAdd), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	tell(t, bd, "keys", theKey)
	const own, set = "/the/operators/agent", "/the/agent/of/the/setting"
	for name, socket := range map[string]string{"with a socket": set, "with none": ""} {
		t.Run(name, func(t *testing.T) {
			old := now
			t.Cleanup(func() { now = old })
			now = func() time.Time { return noon }
			t.Setenv("PATH", bd)
			t.Setenv("SSH_AUTH_SOCK", own)
			_, _, scope := places(t)
			seedDB(t, scope, fakeDB{Next: 2, Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}}})
			in := map[string]string{"sync": "yes"}
			synced := own
			if socket != "" {
				in["socket"], synced = socket, socket
			}
			w := &syncWorld{dir: bd, scope: scope, in: in}
			wantTexts(t, w.ask(t, listAll), "", "", "")
			if ans := w.ask(t, moveReq("open", "closed")); ans.Error != nil || ans.NotSent != "" {
				t.Fatalf("%+v, not sent %q", ans.Error, ans.NotSent)
			}
			var steps []string
			for _, c := range readCalls(t, scope) {
				step, want := strings.Join(c.Args, " "), own
				if step == "dolt pull" || step == "dolt push" {
					want = synced
				}
				if c.Sock != want {
					t.Errorf("%s got the socket %q, want %q", step, c.Sock, want)
				}
				if strings.HasPrefix(step, "dolt ") {
					steps = append(steps, step)
				}
			}
			if want := []string{"dolt pull", "dolt pull", "dolt push"}; !slices.Equal(steps, want) {
				t.Errorf("synced %q, want %q", steps, want)
			}
			if w.agentAsked(t) {
				t.Error("ssh-add ran")
			}
		})
	}
}
