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
	"github.com/ouroboric-dev/gungnir/schema"
)

const notNamed = "the database's remote is not the one that the setting remote names"

// fakeAgent is a script for ssh-add. The keys that the file keys beside it names are those the agent holds; none when
// the file is empty, and no agent at all when there is no file.
const fakeSSHAdd = `#!/bin/sh
d=${0%/*}
echo "$* sock=$SSH_AUTH_SOCK token=${YGG_TRACKER_TOKEN:-none}" >>"$d/ssh-add-calls"
if [ -f "$d/wait-ssh-add" ]; then read -r s <"$d/wait-ssh-add"; exec /bin/sleep "$s"; fi
[ -f "$d/keys" ] || exit 2
n=0
while IFS= read -r line; do printf '%s\n' "$line"; n=1; done <"$d/keys"
[ "$n" -eq 1 ] || { echo "The agent has no identities."; exit 1; }
`

const theKey = "256 " + testFingerprint + " a test key (ED25519)\n"

// syncWorld is a tracker that an entry which syncs in containers can use: a fake engine, a fake agent that holds the
// right key, and a database whose one remote is the named one.
type syncWorld struct {
	dir, scope, home string
	in               map[string]string
}

func newSyncWorld(t *testing.T) *syncWorld {
	t.Helper()
	old, oldNow := limits, now
	t.Cleanup(func() { limits, now = old, oldNow })
	dir := fakeEngine(t)
	if err := os.WriteFile(filepath.Join(dir, "ssh-add"), []byte(fakeSSHAdd), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	tell(t, dir, "keys", theKey)
	t.Setenv("PATH", dir)
	root, home, scope := places(t)
	seedDB(t, scope, fakeDB{
		Next: 2, Remotes: []fakeRemote{{"origin", testRemote}},
		Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}},
	})
	return &syncWorld{dir, scope, home, with(syncingContainer(), "socket", root+"/agent.sock")}
}

// db changes the fake database.
func (w *syncWorld) db(t *testing.T, change func(*fakeDB)) {
	t.Helper()
	db := readDB(t, w.scope)
	change(&db)
	seedDB(t, w.scope, db)
}

// ask runs one request.
func (w *syncWorld) ask(t *testing.T, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	t.Helper()
	req.Version = gungnir.TrackerProtocolVersionSettings
	req.Target = &gungnir.TrackerTarget{Scope: w.scope, Settings: w.in}
	ans := Handle(req)
	data, err := Encode(ans)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.ValidateTrackerAnswer(data); err != nil {
		t.Errorf("the answer does not match the protocol: %v: %s", err, data)
	}
	return ans
}

func addTwo() gungnir.TrackerRequest {
	return gungnir.TrackerRequest{Op: gungnir.TrackerOpAdd, ID: "r1", Title: "two", State: "open"}
}

func moveReq(expected, state string) gungnir.TrackerRequest {
	return gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "bd-1", Expected: expected, State: state}
}

// files is which of the state folder's files are there.
func (w *syncWorld) files(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(w.home, ".local/state/bifrost/beads/*/*"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range found {
		found[i] = filepath.Base(found[i])
	}
	return found
}

func (w *syncWorld) marked(t *testing.T) bool {
	t.Helper()
	f := w.files(t)
	return slices.Contains(f, "not-sent") || slices.Contains(f, "sending")
}

func (w *syncWorld) stateDir(t *testing.T) string {
	t.Helper()
	st, err := openState(w.scope)
	if err != nil {
		t.Fatal(err)
	}
	return st.dir
}

// steps is what each container ran: the arguments of bd, with "sync:" before those of a container that has the network
// and the socket, and "plain:" before the others.
func (w *syncWorld) steps(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range runs(podmanCalls(t, w.dir)) {
		bd := strings.Join(c.Args[slices.Index(c.Args, testImage)+1:], " ")
		sock := slices.Contains(c.Args, "SSH_AUTH_SOCK=/agent.sock")
		offline := slices.Contains(c.Args, "--network")
		switch {
		case sock && !offline:
			out = append(out, "sync: "+bd)
		case !sock && offline:
			out = append(out, "plain: "+bd)
		default:
			t.Errorf("a container of neither shape: %q", c.Args)
		}
	}
	return out
}

func wantSteps(t *testing.T, got []string, prefixes ...string) {
	t.Helper()
	ok := len(got) == len(prefixes)
	for i := 0; ok && i < len(got); i++ {
		ok = strings.HasPrefix(got[i], prefixes[i])
	}
	if !ok {
		t.Errorf("containers:\n%q\nwant\n%q", got, prefixes)
	}
}

func wantRefusal(t *testing.T, ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind, msg string) {
	t.Helper()
	if ans.Error == nil || ans.Error.Kind != kind || ans.Error.Message != msg {
		t.Errorf("got %+v, want %s %q", ans.Error, kind, msg)
	}
}

func TestAChangeSyncs(t *testing.T) {
	bd := fakeBD(t)
	w := newSyncWorld(t)
	t.Setenv("SSH_AUTH_SOCK", "/the/operators/agent")
	t.Setenv("YGG_TRACKER_TOKEN", "not-a-real-token-1234")
	const list, pull, push = "plain: --json dolt remote list", "sync: dolt pull", "sync: dolt push"
	for name, tc := range map[string]struct {
		req  gungnir.TrackerRequest
		work []string
	}{
		"add":    {addTwo(), []string{"plain: --json list", "plain: --json create", "plain: --json show"}},
		"update": {moveReq("open", "in_progress"), []string{"plain: --json show", "plain: --json update"}},
		"delete": {gungnir.TrackerRequest{Op: gungnir.TrackerOpDelete, Key: "bd-1"}, []string{"plain: --json show", "plain: --json delete"}},
	} {
		t.Run(name, func(t *testing.T) {
			w.db(t, func(db *fakeDB) { db.Issues = []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}} })
			forget(t, w.dir)
			ans := w.ask(t, tc.req)
			if ans.Error != nil || ans.NotSent != "" {
				t.Fatalf("%+v, not sent %q", ans.Error, ans.NotSent)
			}
			wantSteps(t, w.steps(t), slices.Concat([]string{list, pull}, tc.work, []string{push})...)
			calls := podmanCalls(t, w.dir)
			if calls[0].Args[0] != "image" {
				t.Errorf("first call %q", calls[0].Args)
			}
			for _, c := range calls {
				if slices.Contains(c.Env, "SSH_AUTH_SOCK") || slices.Contains(c.Env, "YGG_TRACKER_TOKEN") {
					t.Errorf("podman got %v", c.Env)
				}
				if slices.Contains(c.Args, "SSH_AUTH_SOCK=/agent.sock") != slices.Contains(c.Args, w.in["socket"]+":/agent.sock") {
					t.Errorf("socket and variable differ: %q", c.Args)
				}
			}
			if w.marked(t) {
				t.Errorf("a mark is left: %v", w.files(t))
			}
			if f := w.files(t); !slices.Contains(f, "last-pull") || !slices.Contains(f, "last-sync") {
				t.Errorf("files %v", f)
			}
		})
	}

	// A request that is refused for its own content is refused before a sync.
	for _, req := range []gungnir.TrackerRequest{
		{Op: gungnir.TrackerOpAdd, ID: "r2", State: "open"},
		{Op: gungnir.TrackerOpUpdate, Key: "bd-1", Comment: "c"},
		{Op: gungnir.TrackerOpDelete, Key: "--all"},
	} {
		forget(t, w.dir)
		if ans := w.ask(t, req); ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid {
			t.Errorf("%s: got %+v", req.Op, ans.Error)
		}
		if calls := podmanCalls(t, w.dir); len(calls) != 0 {
			t.Errorf("%s: podman ran: %q", req.Op, calls)
		}
	}

	t.Run("on the host", func(t *testing.T) {
		t.Setenv("PATH", bd)
		w := &syncWorld{dir: w.dir, scope: w.scope, home: w.home, in: map[string]string{
			"sync": "yes", "socket": w.in["socket"], "remote": testRemote,
		}}
		seedDB(t, w.scope, fakeDB{
			Next: 2, Remotes: []fakeRemote{{"origin", testRemote}}, Issues: []fakeIssue{{ID: "bd-1", Status: "open", Title: "one"}},
		})
		if err := os.Remove(filepath.Join(w.scope, ".beads", "fakebd-calls.jsonl")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if ans := w.ask(t, moveReq("open", "in_progress")); ans.Error != nil || ans.NotSent != "" {
			t.Fatalf("%+v, not sent %q", ans.Error, ans.NotSent)
		}
		var got []string
		for _, c := range readCalls(t, w.scope) {
			sock := "the operator's"
			if c.Sock == w.in["socket"] {
				sock = "the setting's"
			}
			got = append(got, strings.Join(c.Args[:2], " ")+" with "+sock)
		}
		want := []string{
			"--json dolt with the operator's", "dolt pull with the setting's", "--json show with the operator's",
			"--json update with the operator's", "dolt push with the setting's",
		}
		if !slices.Equal(got, want) {
			t.Errorf("bd calls %q, want %q", got, want)
		}
	})
}

func TestAChangeNeedsAPull(t *testing.T) {
	w := newSyncWorld(t)
	limits.lock = 300 * time.Millisecond
	// refused wants every kind of change refused with msg, with no write and the database as it was.
	refused := func(t *testing.T, msg string, steps ...string) {
		t.Helper()
		before := readDB(t, w.scope)
		for _, req := range []gungnir.TrackerRequest{
			addTwo(), moveReq("", "closed"), {Op: gungnir.TrackerOpDelete, Key: "bd-1"},
		} {
			forget(t, w.dir)
			wantRefusal(t, w.ask(t, req), gungnir.TrackerErrorUnreachable, msg)
			wantSteps(t, w.steps(t), steps...)
		}
		after := readDB(t, w.scope)
		if !slices.EqualFunc(before.Issues, after.Issues, func(a, b fakeIssue) bool { return a.ID == b.ID && a.Status == b.Status }) {
			t.Errorf("the database changed: %+v", after.Issues)
		}
		if w.marked(t) {
			t.Errorf("a mark is left: %v", w.files(t))
		}
	}
	reached := []string{"plain: --json dolt remote list", "sync: dolt pull"}

	for name, tc := range map[string]struct {
		pull fakeStep
		msg  string
	}{
		"the pull fails": {
			fakeStep{Code: 1, Say: "Error: could not read from the remote\nhint: a long guide"},
			"the pull failed: could not read from the remote; nothing was written",
		},
		"no remote, exit 0": {
			fakeStep{Say: "No remote is configured; skipping."},
			"the pull failed: No remote is configured; skipping.; nothing was written",
		},
		"silent, exit 0": {
			fakeStep{Say: "Pulling..."},
			"the pull failed: bd did not say that the pull is complete; nothing was written",
		},
		"not the whole line": {
			fakeStep{Say: "not Pull complete."},
			"the pull failed: bd did not say that the pull is complete; nothing was written",
		},
		"the copies disagree": {
			fakeStep{Code: 1, Say: "Error: pull failed: merge conflict in table issues"},
			"this machine's copy and the tracker's disagree, so a person must decide; nothing was written: pull failed: merge conflict in table issues",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w.db(t, func(db *fakeDB) { db.Pull = tc.pull })
			defer w.db(t, func(db *fakeDB) { db.Pull = fakeStep{} })
			refused(t, tc.msg, reached...)
		})
	}

	for name, tc := range map[string]struct {
		keys, msg string
	}{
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
			refused(t, tc.msg+nothing)
		})
	}

	t.Run("the lock is taken", func(t *testing.T) {
		f, err := os.OpenFile(filepath.Join(w.stateDir(t), "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor
			t.Fatal(err)
		}
		start := time.Now()
		refused(t, "another command of the tracker is still running; nothing was written")
		if d := time.Since(start); d < 900*time.Millisecond || d > 6*time.Second {
			t.Errorf("three changes waited %s", d)
		}
	})
}

func TestTheRemoteIsTheOneNamed(t *testing.T) {
	w := newSyncWorld(t)
	for name, remotes := range map[string][]fakeRemote{
		"another": {{"origin", "git+ssh://git@example.org/other/tracker.git"}},
		"two":     {{"origin", testRemote}, {"second", testRemote}},
		"none":    nil,
		"a part":  {{"origin", testRemote + "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			w.db(t, func(db *fakeDB) { db.Remotes = remotes })
			forget(t, w.dir)
			ans := w.ask(t, moveReq("", "closed"))
			wantRefusal(t, ans, gungnir.TrackerErrorUnreachable, notNamed+nothing)
			wantSteps(t, w.steps(t), "plain: --json dolt remote list")
			if db := readDB(t, w.scope); db.Issues[0].Status != "open" {
				t.Errorf("the database changed: %+v", db.Issues)
			}
		})
	}
}

func TestAChangeThatIsNotSent(t *testing.T) {
	w := newSyncWorld(t)
	failing := fakeStep{Code: 1, Say: "Error: the remote hung up"}
	const unsent = "the push failed: the remote hung up; the change is safe on this machine; the next operation tries again, and bifrost-beads sync sends it now"
	w.db(t, func(db *fakeDB) { db.Push = failing })

	first := w.ask(t, addTwo())
	if first.Error != nil || first.Item == nil || first.NotSent != unsent {
		t.Fatalf("add: %+v, not sent %q", first.Error, first.NotSent)
	}
	if !w.marked(t) || slices.Contains(w.files(t), "last-sync") {
		t.Fatalf("files %v", w.files(t))
	}
	// Sent again: no second item, and the first is still unsent.
	again := w.ask(t, addTwo())
	if again.Error != nil || again.Item == nil || again.Item.Key != first.Item.Key || again.NotSent != "the push failed: the remote hung up"+earlierUnsent {
		t.Fatalf("add again: %+v, not sent %q", again.Error, again.NotSent)
	}
	// The next change sends it, also when it is refused itself.
	w.db(t, func(db *fakeDB) { db.Push = fakeStep{} })
	moved := w.ask(t, moveReq("closed", "open"))
	if moved.Error == nil || moved.Error.Kind != gungnir.TrackerErrorMoved || moved.NotSent != "" {
		t.Fatalf("moved: %+v, not sent %q", moved.Error, moved.NotSent)
	}
	if db := readDB(t, w.scope); len(db.Sent) != 2 || db.Sent[1].ID != first.Item.Key {
		t.Errorf("sent %+v", db.Sent)
	}
	if w.marked(t) {
		t.Errorf("a mark is left: %v", w.files(t))
	}

	// A change that is refused after a part of it was written is sent too, and says when it was not.
	w.db(t, func(db *fakeDB) { db.Push, db.RefuseComments = failing, true })
	part := w.ask(t, gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "bd-1", State: "closed", Comment: "c", ID: "c1"})
	if part.Error == nil || part.Error.Kind != gungnir.TrackerErrorUnreachable || part.NotSent != unsent {
		t.Errorf("part: %+v, not sent %q", part.Error, part.NotSent)
	}
}

func TestASyncEndsInTime(t *testing.T) {
	// The shares are shortened, each as the whole of it is: the lock, the checks, the pull, the work, the push and the
	// removal. A fake that waits far past a share is cut off there.
	const long = "20s"
	short := func() {
		limits.lock, limits.checks, limits.pull = time.Second, 2*time.Second, time.Second
		limits.work, limits.push, limits.remove = 2*time.Second, time.Second, 500*time.Millisecond
		limits.beforeWork, limits.beforeWrite = 3*time.Second, 200*time.Millisecond
	}
	whole := func() time.Duration {
		return limits.lock + limits.checks + limits.pull + limits.work + limits.push + limits.remove
	}
	ask := func(t *testing.T, w *syncWorld, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
		t.Helper()
		start := time.Now()
		ans := w.ask(t, req)
		// A second more for what is not waited for: starting programs, and ending those that were cut off.
		if d := time.Since(start); d > whole()+time.Second {
			t.Errorf("took %s, of %s", d, whole())
		}
		return ans
	}
	const late = "bd did not answer in time; a change may have been made"

	t.Run("the pull", func(t *testing.T) {
		w := newSyncWorld(t)
		short()
		w.db(t, func(db *fakeDB) { db.Pull.Wait = long })
		wantRefusal(t, ask(t, w, addTwo()), gungnir.TrackerErrorUnreachable, "the pull did not end in time; nothing was written")
		if last := podmanCalls(t, w.dir); last[len(last)-1].Args[0] != "rm" {
			t.Errorf("the late container is not removed: %q", last[len(last)-1].Args)
		}
	})
	t.Run("a write", func(t *testing.T) {
		w := newSyncWorld(t)
		short()
		w.db(t, func(db *fakeDB) {
			db.Waits, db.Push.Code, db.Push.Say = map[string]string{"update": long}, 1, "Error: no"
		})
		ans := ask(t, w, moveReq("", "closed"))
		wantRefusal(t, ans, gungnir.TrackerErrorUnreachable, late)
		if ans.NotSent == "" || !w.marked(t) {
			t.Errorf("not sent %q, files %v", ans.NotSent, w.files(t))
		}
	})
	t.Run("the push", func(t *testing.T) {
		w := newSyncWorld(t)
		short()
		w.db(t, func(db *fakeDB) { db.Push.Wait = long })
		ans := ask(t, w, moveReq("", "closed"))
		if ans.Error != nil || !strings.HasPrefix(ans.NotSent, "the push did not end in time; the change is safe") || !w.marked(t) {
			t.Errorf("%+v, not sent %q, files %v", ans.Error, ans.NotSent, w.files(t))
		}
	})
	t.Run("a removal", func(t *testing.T) {
		w := newSyncWorld(t)
		short()
		tell(t, w.dir, "wait-rm", long)
		// An unsent change and a read that is late: its container is left, so no push follows.
		tell(t, w.stateDir(t), "not-sent", "")
		w.db(t, func(db *fakeDB) { db.Waits = map[string]string{"show": long} })
		ans := ask(t, w, moveReq("", "closed"))
		if ans.Error == nil || !strings.Contains(ans.Error.Message, "; the container bifrost-beads-bd-") ||
			!strings.HasPrefix(ans.NotSent, "a container could not be removed") {
			t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
		}
		var removals int
		for _, c := range podmanCalls(t, w.dir) {
			if c.Args[0] == "rm" {
				removals++
			}
		}
		if removals != 1 {
			t.Errorf("%d removals were started", removals)
		}
	})
	t.Run("the checks", func(t *testing.T) {
		w := newSyncWorld(t)
		short()
		tell(t, w.dir, "wait-ssh-add", "20")
		wantRefusal(t, ask(t, w, addTwo()), gungnir.TrackerErrorUnreachable, "the SSH agent is not running"+nothing)
	})
	t.Run("all together", func(t *testing.T) {
		w := newSyncWorld(t)
		short()
		tell(t, w.dir, "wait-image", "1200ms")
		tell(t, w.dir, "wait-rm", long)
		w.db(t, func(db *fakeDB) {
			db.Pull.Wait, db.Push.Wait = "600ms", long
			db.Waits = map[string]string{"show": "800ms", "update": "700ms"}
		})
		f, err := os.OpenFile(filepath.Join(w.stateDir(t), "lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor
			t.Fatal(err)
		}
		time.AfterFunc(700*time.Millisecond, func() { _ = f.Close() })
		ans := ask(t, w, moveReq("", "closed"))
		if ans.Error != nil || !strings.HasPrefix(ans.NotSent, "the push did not end in time") {
			t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
		}
	})

	// The time that is left is judged by the clock. It jumps when the pull is done, as if the lock, the checks and the
	// pull had used that much.
	for name, tc := range map[string]struct {
		used  time.Duration
		stops bool
	}{
		"every phase used its whole share":   {25 * time.Second, false},
		"and with a second less than needed": {26 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			base := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			now = func() time.Time {
				for _, c := range readCallsIfAny(t, w.scope) {
					if slices.Equal(c.Args, []string{"dolt", "pull"}) {
						return base.Add(tc.used)
					}
				}
				return base
			}
			ans := w.ask(t, moveReq("", "closed"))
			if !tc.stops {
				if ans.Error != nil {
					t.Errorf("got %+v", ans.Error)
				}
				return
			}
			wantRefusal(t, ans, gungnir.TrackerErrorUnreachable, "too little time is left for the change; nothing was written")
			wantSteps(t, w.steps(t), "plain: --json dolt remote list", "sync: dolt pull")
		})
	}

	t.Run("no write starts with too little of the work's share left", func(t *testing.T) {
		w := newSyncWorld(t)
		limits.work, limits.beforeWrite = 3*time.Second, 2*time.Second
		w.db(t, func(db *fakeDB) { db.Waits = map[string]string{"show": "1200ms"} })
		wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
			"too little time is left for the change; nothing was written")
		wantSteps(t, w.steps(t), "plain: --json dolt remote list", "sync: dolt pull", "plain: --json show")
		if w.marked(t) {
			t.Errorf("a mark is left: %v", w.files(t))
		}
	})
}

func TestNoKeyPathInAnAnswer(t *testing.T) {
	w := newSyncWorld(t)
	for said, want := range map[string]string{
		"Error: cannot read /home/x/.ssh/id_test now":      "cannot read [path] now",
		"Error: cannot read ~/.ssh/id_test now":            "cannot read [path] now",
		"Error: cannot read .ssh/id_test now":              "cannot read [path] now",
		`Error: cannot read "/home/x/my keys/id test" now`: "cannot read [path] now",
		"Error: cannot read '/home/x/my keys/id test' now": "cannot read [path] now",
		`Error: Load key "id_test": invalid format`:        "Load key [path]: invalid format",
		"Error: Load key 'id_test': invalid format":        "Load key [path]: invalid format",
		"Error: bad\x1b[31m\ttext\x7f, can't go on":        "bad [31m text , can't go on",
	} {
		w.db(t, func(db *fakeDB) { db.Pull, db.Push = fakeStep{Code: 1, Say: said}, fakeStep{} })
		wantRefusal(t, w.ask(t, moveReq("", "open")), gungnir.TrackerErrorUnreachable, "the pull failed: "+want+"; nothing was written")
		w.db(t, func(db *fakeDB) { db.Pull, db.Push = fakeStep{}, fakeStep{Code: 1, Say: said} })
		ans := w.ask(t, moveReq("", "open"))
		if ans.Error != nil || !strings.HasPrefix(ans.NotSent, "the push failed: "+want+"; the change is safe") {
			t.Errorf("%q: %+v, not sent %q", said, ans.Error, ans.NotSent)
		}
	}
	w.db(t, func(db *fakeDB) { db.Pull = fakeStep{Code: 1, Say: "Error: " + strings.Repeat("é", 600)} })
	ans := w.ask(t, moveReq("", "open"))
	if ans.Error == nil || len(ans.Error.Message) > len("the pull failed: ; nothing was written")+500 {
		t.Errorf("got %+v", ans.Error)
	}
}

// ran waits until a container whose bd got this word was started.
func (w *syncWorld) ran(t *testing.T, word string) bool {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(filepath.Join(w.dir, "calls.jsonl")) //nolint:gosec // beside the fake
		if strings.Contains(string(data), `"`+word+`"`) {
			return true
		}
	}
	t.Errorf("no container ran %s", word)
	return false
}

// A creds entry reaches the pull without any agent check: there is no ssh-add on PATH at all.
func TestReadySkipsAgentForCreds(t *testing.T) {
	dir := fakeEngine(t) // podman and the fake bd only; no ssh-add
	t.Setenv("PATH", dir)
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("CONTAINER_HOST", "")
	root, home, scope := places(t)
	seedDB(t, scope, fakeDB{
		Next: 2, Remotes: []fakeRemote{{"origin", testCredsRemote}},
		Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}},
	})
	w := &syncWorld{
		dir: dir, scope: scope, home: home,
		in: map[string]string{
			"run": "container", "image": testImage, "remote": testCredsRemote,
			"auth": "creds", "creds": root + "/.dolt",
		},
	}
	if ans := w.ask(t, moveReq("open", "in_progress")); ans.Error != nil {
		t.Fatalf("a creds entry did not sync: %+v", ans.Error)
	}
	pulled, pushed := false, false
	for _, c := range runs(podmanCalls(t, dir)) {
		for _, a := range c.Args {
			if strings.Contains(a, "/agent.sock") {
				t.Errorf("a creds container has the agent's socket: %q", c.Args)
			}
		}
		switch bd := strings.Join(c.Args[slices.Index(c.Args, testImage)+1:], " "); bd {
		case "dolt pull", "dolt push":
			if bd == "dolt pull" {
				pulled = true
			} else {
				pushed = true
			}
			if !hasPair(c.Args, "-v", root+"/.dolt:/tmp/.dolt:ro,z") {
				t.Errorf("a syncing container has no creds mount: %q", c.Args)
			}
		}
	}
	if !pulled || !pushed {
		t.Errorf("pulled %v, pushed %v", pulled, pushed)
	}
}

// A container of a command that writes may still be writing when it cannot be removed.
func TestNoPushBesideAContainerThatWrites(t *testing.T) {
	w := newSyncWorld(t)
	limits.remove = 300 * time.Millisecond
	tell(t, w.dir, "on", "update")
	tell(t, w.dir, "after-run", "kill")
	tell(t, w.dir, "wait-rm", "20s")
	ans := w.ask(t, moveReq("", "closed"))
	if ans.Error == nil || !strings.Contains(ans.Error.Message, "could not be removed") {
		t.Fatalf("got %+v", ans.Error)
	}
	wantSteps(t, w.steps(t), "plain: --json dolt remote list", "sync: dolt pull", "plain: --json show", "plain: --json update")
	const why = "a container could not be removed and may write still, so nothing was sent; "
	if !w.marked(t) || !strings.HasPrefix(ans.NotSent, why) {
		t.Errorf("not sent %q, files %v", ans.NotSent, w.files(t))
	}
}

// No push follows a container that is left, one of a read too.
func TestNoPushBesideAContainerThatIsLeft(t *testing.T) {
	w := newSyncWorld(t)
	limits.remove = 300 * time.Millisecond
	tell(t, w.stateDir(t), "not-sent", "")
	tell(t, w.dir, "on", "show")
	tell(t, w.dir, "after-run", "kill")
	tell(t, w.dir, "wait-rm", "20s")
	ans := w.ask(t, moveReq("", "closed"))
	if ans.Error == nil || !strings.Contains(ans.Error.Message, "could not be removed") {
		t.Fatalf("got %+v", ans.Error)
	}
	wantSteps(t, w.steps(t), "plain: --json dolt remote list", "sync: dolt pull", "plain: --json show")
	const why = "a container could not be removed and may write still, so nothing was sent; "
	if !w.marked(t) || !strings.HasPrefix(ans.NotSent, why) {
		t.Errorf("not sent %q, files %v", ans.NotSent, w.files(t))
	}
}

// The list of remotes is read strictly: one remote, origin, with both addresses the setting's, and each key once in
// one spelling.
func TestTheListOfRemotesIsReadStrictly(t *testing.T) {
	const unread = "bd dolt remote list answered output this adapter cannot read"
	one := func(name, url, sql, more string) string {
		return `[{"name":"` + name + `","url":"` + url + `","sql_url":"` + sql + `","status":"ok"` + more + `}]`
	}
	for name, tc := range map[string]struct{ list, why string }{
		"another name":          {one("upstream", testRemote, testRemote, ""), notNamed},
		"another address, SQL":  {one("origin", testRemote, "file:///data/x", ""), notNamed},
		"no address, SQL":       {`[{"name":"origin","url":"` + testRemote + `"}]`, notNamed},
		"url in another case":   {`[{"name":"origin","URL":"` + testRemote + `","sql_url":"` + testRemote + `"}]`, unread},
		"a key twice":           {one("origin", "file:///data/x", testRemote, `,"url":"`+testRemote+`"`), unread},
		"a key in two cases":    {one("origin", testRemote, testRemote, `,"URL":"file:///data/x"`), unread},
		"a second list follows": {one("origin", testRemote, testRemote, "") + " []", unread},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			w.db(t, func(db *fakeDB) { db.RemoteList = tc.list })
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable, tc.why+nothing)
			wantSteps(t, w.steps(t), "plain: --json dolt remote list")
		})
	}
}
