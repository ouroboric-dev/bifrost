// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/ouroboric-dev/gungnir"
)

func entries(t *testing.T, dir string) []string {
	t.Helper()
	found, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range found {
		names = append(names, e.Name())
	}
	return names
}

func TestStateFolder(t *testing.T) {
	w := newSyncWorld(t)
	sum := sha256.Sum256([]byte(w.scope))
	want := filepath.Join(w.home, ".local/state/bifrost/beads", hex.EncodeToString(sum[:])[:32])
	root := filepath.Dir(w.scope)
	link(t, w.scope, root+"/link")
	mkdir(t, root+"/xdg")
	for name, xdg := range map[string]string{"unset": "-", "empty": "", "another": root + "/xdg"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", xdg)
			if xdg == "-" {
				if err := os.Unsetenv("XDG_STATE_HOME"); err != nil {
					t.Fatal(err)
				}
			}
			for _, scope := range []string{w.scope, root + "/link"} {
				s, err := parseSettings(scope, w.in)
				if err != nil {
					t.Fatal(err)
				}
				st, err := openState(s.dir)
				if err != nil || st.dir != want {
					t.Errorf("%s: %v, %v, want %s", scope, st, err, want)
				}
			}
		})
	}
	// A folder that is there with a wider mode is narrowed.
	if err := os.Chmod(want, 0o755); err != nil { //nolint:gosec // the test widens it
		t.Fatal(err)
	}
	if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil {
		t.Fatalf("%+v", ans.Error)
	}
	for _, dir := range []string{want, filepath.Dir(want), filepath.Dir(filepath.Dir(want))} {
		info, err := os.Stat(dir)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", dir, info.Mode(), err)
		}
	}
	if got := entries(t, w.scope); !slices.Equal(got, []string{".beads"}) {
		t.Errorf("the scope folder holds %v", got)
	}
	if got := entries(t, w.scope+"/.beads"); !slices.Equal(got, []string{"fakebd-calls.jsonl", "fakebd.json", "metadata.json"}) {
		t.Errorf("the database folder holds %v", got)
	}
	if got := entries(t, root+"/xdg"); len(got) != 0 {
		t.Errorf("XDG_STATE_HOME was used: %v", got)
	}
	for _, home := range []string{"", "home"} {
		t.Setenv("HOME", home)
		if _, err := openState(w.scope); err == nil {
			t.Errorf("HOME %q was taken", home)
		}
	}
}

func TestStateFollowsNoLink(t *testing.T) {
	files := []string{"lock", "not-sent", "sending", "held", "last-pull", "last-sync"}
	// unusable makes one path of the state folder something that must not be used, and wants a change refused.
	unusable := func(t *testing.T, name string, put func(t *testing.T, path, target string)) {
		w := newSyncWorld(t)
		dir := w.stateDir(t)
		path := map[string]string{"bifrost": filepath.Dir(filepath.Dir(dir)), "beads": filepath.Dir(dir), "id": dir}[name]
		if path == "" {
			path = filepath.Join(dir, name)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(filepath.Dir(w.scope), "elsewhere")
		put(t, path, target)
		ans := w.ask(t, moveReq("", "closed"))
		shown := "~" + path[len(w.home):]
		kind := "a regular file"
		if name == "bifrost" || name == "beads" || name == "id" {
			kind = "a folder"
		}
		wantRefusal(t, ans, gungnir.TrackerErrorUnreachable,
			"the state folder cannot be used: "+shown+" is not "+kind+"; nothing was written")
		if len(runs(podmanCalls(t, w.dir))) != 0 {
			t.Errorf("a container started: %q", w.steps(t))
		}
	}
	for _, name := range []string{"bifrost", "beads", "id"} {
		t.Run("a link for "+name, func(t *testing.T) {
			var at string
			unusable(t, name, func(t *testing.T, path, target string) {
				mkdir(t, target)
				at = target
				link(t, target, path)
			})
			if got := entries(t, at); len(got) != 0 {
				t.Errorf("the link's target holds %v", got)
			}
		})
	}
	for _, name := range files {
		t.Run("a link for "+name, func(t *testing.T) {
			var at string
			unusable(t, name, func(t *testing.T, path, target string) {
				tell(t, filepath.Dir(target), filepath.Base(target), "as it was")
				at = target
				link(t, target, path)
			})
			if data, err := os.ReadFile(at); err != nil || string(data) != "as it was" { //nolint:gosec // the test's file
				t.Errorf("the link's target: %q %v", data, err)
			}
		})
		t.Run("a dangling link for "+name, func(t *testing.T) {
			var at string
			unusable(t, name, func(t *testing.T, path, target string) {
				at = target
				link(t, target, path)
			})
			if _, err := os.Lstat(at); !os.IsNotExist(err) {
				t.Errorf("the link's target was made: %v", err)
			}
		})
		t.Run("a folder for "+name, func(t *testing.T) {
			unusable(t, name, func(t *testing.T, path, _ string) { mkdir(t, path) })
		})
		t.Run("a pipe for "+name, func(t *testing.T) {
			unusable(t, name, func(t *testing.T, path, _ string) {
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// startChange runs one change in a process of its own, this test program, and returns it.
func startChange(t *testing.T, w *syncWorld) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperChange$") //nolint:gosec // this test program
	cmd.Env = append(os.Environ(), "BEADS_TEST_SCOPE="+w.scope, "BEADS_TEST_SOCKET="+w.in["socket"])
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestHelperChange(t *testing.T) {
	scope := os.Getenv("BEADS_TEST_SCOPE")
	if scope == "" {
		t.Skip("run by TestNoMarkIsLost in a process of its own")
	}
	s, err := parseSettings(scope, with(syncingContainer(), "socket", os.Getenv("BEADS_TEST_SOCKET")))
	if err != nil {
		t.Fatal(err)
	}
	req := moveReq("", "closed")
	req.Version, req.Target = 2, &gungnir.TrackerTarget{Scope: scope}
	newRunner(scope, s).operate(gungnir.TrackerAnswer{Version: 2, Op: req.Op}, req)
}

// waitForPush waits until a push has begun.
func waitForPush(t *testing.T, w *syncWorld) bool {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		for _, c := range readCallsIfAny(t, w.scope) {
			if slices.Equal(c.Args, []string{"dolt", "push"}) {
				return true
			}
		}
	}
	t.Error("no push began") // not Fatal: this is called from a goroutine too
	return false
}

func TestNoMarkIsLost(t *testing.T) {
	t.Run("a mark that is made while the push runs", func(t *testing.T) {
		w := newSyncWorld(t)
		w.db(t, func(db *fakeDB) { db.Push.Wait = "1s" })
		done := make(chan error, 1)
		go func() {
			if !waitForPush(t, w) {
				done <- nil
				return
			}
			if f := w.files(t); !slices.Contains(f, "sending") || slices.Contains(f, "not-sent") {
				t.Errorf("in the push: %v", f)
			}
			st, err := openState(w.scope)
			if err == nil {
				err = st.mark()
			}
			done <- err
		}()
		if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil || ans.NotSent != "" {
			t.Fatalf("%+v, not sent %q", ans.Error, ans.NotSent)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if f := w.files(t); !slices.Contains(f, "not-sent") || slices.Contains(f, "sending") {
			t.Errorf("after the push: %v", f)
		}
	})
	t.Run("a push that fails, and held", func(t *testing.T) {
		w := newSyncWorld(t)
		tell(t, w.stateDir(t), "held", "")
		w.db(t, func(db *fakeDB) { db.Push = fakeStep{Code: 1, Say: "Error: no"} })
		w.ask(t, moveReq("", "closed"))
		if f := w.files(t); !slices.Contains(f, "sending") || !slices.Contains(f, "held") {
			t.Fatalf("after a push that failed: %v", f)
		}
		w.db(t, func(db *fakeDB) { db.Push = fakeStep{} })
		forget(t, w.dir)
		// A change that writes nothing sends what is marked.
		w.ask(t, moveReq("open", "closed"))
		wantSteps(t, w.steps(t), "plain: --json dolt remote list", "sync: dolt pull", "plain: --json show", "sync: dolt push")
		if f := w.files(t); w.marked(t) || !slices.Contains(f, "held") {
			t.Errorf("after the next change: %v", f)
		}
	})
	t.Run("an adapter that is killed in its push", func(t *testing.T) {
		w := newSyncWorld(t)
		w.db(t, func(db *fakeDB) { db.Push.Wait = "20s" })
		cmd := startChange(t, w)
		if !waitForPush(t, w) {
			t.FailNow()
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		if f := w.files(t); !slices.Contains(f, "sending") {
			t.Fatalf("after the kill: %v", f)
		}
		w.db(t, func(db *fakeDB) { db.Push.Wait = "" })
		forget(t, w.dir)
		ans := w.ask(t, moveReq("open", "in_progress"))
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorMoved || w.marked(t) {
			t.Errorf("%+v, files %v", ans.Error, w.files(t))
		}
		if db := readDB(t, w.scope); len(db.Sent) != 1 || db.Sent[0].Status != "closed" {
			t.Errorf("sent %+v", db.Sent)
		}
	})
}
