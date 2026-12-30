// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
	"unsafe"

	"github.com/ouroboric-dev/bifrost/trackers/beads"
)

const (
	testImage  = "localhost/test/bd:1"
	testRemote = "git+ssh://git@example.org/org/tracker.git"
	testPrint  = "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
)

const fakeSSHAdd = `#!/bin/sh
d=${0%/*}
echo "$*" >>"$d/ssh-add-calls"
[ -f "$d/keys" ] || exit 2
while IFS= read -r line; do printf '%s\n' "$line"; done <"$d/keys"
`

// world is a tracker that the second face can serve: a fake engine and agent, which are all that PATH holds.
type world struct {
	dir, root, home, scope, state string
	sets                          []string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	old := beads.StepLimit
	t.Cleanup(func() { beads.StepLimit = old })
	dir := t.TempDir()
	for name, pkg := range map[string]string{"podman": "fakepodman", "inside-bd": "fakebd"} {
		out, err := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(dir, name), "../../internal/"+pkg).CombinedOutput() //nolint:gosec // builds a fake from a fixed path
		if err != nil {
			t.Fatalf("building %s: %v\n%s", name, err, out)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{dir: dir, root: root, home: root + "/home", scope: root + "/tracker"}
	for _, d := range []string{w.home, w.scope + "/.beads"} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write(t, dir+"/image", testImage)
	write(t, dir+"/keys", "256 "+testPrint+" a test key (ED25519)\n")
	// metadata.json, as bd itself would write it: a sync refuses a folder without one.
	write(t, w.scope+"/.beads/metadata.json", `{"database":"data","backend":"dolt","dolt_mode":"embedded"}`)
	if err := os.WriteFile(dir+"/ssh-add", []byte(fakeSSHAdd), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	w.db(t, map[string]any{
		"next": 2, "remotes": []any{map[string]string{"name": "origin", "url": testRemote}},
		"issues": []any{map[string]string{"id": "bd-1", "title": "one", "status": "open"}},
	})
	sum := sha256.Sum256([]byte(w.scope))
	w.state = w.home + "/.local/state/bifrost/beads/" + hex.EncodeToString(sum[:])[:32]
	w.sets = []string{
		"run=container", "image=" + testImage, "name=oj", "actor=ada", "socket=" + root + "/agent.sock",
		"remote=" + testRemote, "fingerprint=" + testPrint,
	}
	t.Setenv("PATH", dir)
	t.Setenv("HOME", w.home)
	t.Setenv("CONTAINER_HOST", "unix://"+root+"/podman.sock")
	t.Setenv("SSH_AUTH_SOCK", "")
	return w
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// db writes the fake database: the keys given, over those it has.
func (w *world) db(t *testing.T, change map[string]any) {
	t.Helper()
	db := map[string]any{}
	if data, err := os.ReadFile(w.scope + "/.beads/fakebd.json"); err == nil {
		if err := json.Unmarshal(data, &db); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range change {
		db[k] = v
	}
	data, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	write(t, w.scope+"/.beads/fakebd.json", string(data))
}

// args is a command line of the program: the command, the scope, the settings and the rest.
func (w *world) args(command string, rest ...string) []string {
	args := []string{command, "--scope", w.scope}
	for _, s := range w.sets {
		args = append(args, "--set", s)
	}
	return append(args, rest...)
}

func script(args []string, stdin string) (int, string, string) {
	var out, errb bytes.Buffer
	code := beads.Script(args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

// runs is what each container that was started ran: the arguments of podman run. It forgets them.
func (w *world) runs(t *testing.T) [][]string {
	t.Helper()
	data, err := os.ReadFile(w.dir + "/calls.jsonl")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_ = os.Remove(w.dir + "/calls.jsonl")
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call struct{ Args []string }
		if line == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		if call.Args[0] == "run" {
			out = append(out, call.Args)
		}
	}
	return out
}

func bdArgs(run []string) string {
	return strings.Join(run[slices.Index(run, testImage)+1:], " ")
}

func (w *world) has(name string) bool {
	_, err := os.Lstat(w.state + "/" + name)
	return err == nil
}

// locked says whether the lock cannot be taken now in this way.
func (w *world) locked(t *testing.T, how int) bool {
	t.Helper()
	f, err := os.OpenFile(w.state+"/lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	return syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB) != nil //nolint:gosec // a descriptor
}

// started waits until a container with these arguments of bd was started.
func (w *world) started(t *testing.T, bd string) bool {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(w.dir + "/calls.jsonl")
		if strings.Contains(string(data), bd) {
			return true
		}
	}
	t.Errorf("no container ran %s", bd)
	return false
}

// built is the program, built before a test sets PATH and HOME.
func built(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bifrost-beads")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil { //nolint:gosec // fixed arguments
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestScriptBd(t *testing.T) {
	bin := built(t)
	w := newWorld(t)

	code, out, errb := script(w.args("bd", "--", "--json", "list", "--all"), "")
	if code != 0 || !strings.Contains(out, `"id":"bd-1"`) || errb != "" {
		t.Fatalf("code %d, out %q, err %q", code, out, errb)
	}
	got := w.runs(t)
	if len(got) != 1 || bdArgs(got[0]) != "--json list --all" {
		t.Fatalf("containers %q", got)
	}
	if !slices.Contains(got[0], "--network") || slices.Contains(got[0], "-i") || slices.Contains(got[0], "SSH_AUTH_SOCK=/agent.sock") {
		t.Errorf("not the plain shape: %q", got[0])
	}
	if w.has("not-sent") {
		t.Error("a command without --changes made the mark")
	}

	// Standard input goes to bd for an argument - or one that ends in =-, and for no other.
	for _, arg := range []string{"-", "--body-file=-"} {
		code, out, _ := script(w.args("bd", "--", "--json", "create", arg), "the text")
		if got := w.runs(t); code != 0 || out != "the text" || len(got) != 1 || !slices.Contains(got[0], "-i") {
			t.Errorf("%s: code %d, out %q, %q", arg, code, out, got)
		}
	}
	// comment --stdin reads its text from standard input, so the container runs with -i and bd sees the piped text.
	code, out, _ = script(w.args("bd", "--", "--json", "comment", "bd-1", "--stdin"), "the text")
	if got := w.runs(t); code != 0 || out != "the text" || len(got) != 1 || !slices.Contains(got[0], "-i") ||
		bdArgs(got[0]) != "--json comment bd-1 --stdin" {
		t.Errorf("comment --stdin: code %d, out %q, %q", code, out, got)
	}
	for _, arg := range []string{"a-", "--x=-y", "--stdin=x"} {
		_, _, _ = script(w.args("bd", "--", "--json", "create", arg), "the text")
		if got := w.runs(t); len(got) != 1 || slices.Contains(got[0], "-i") {
			t.Errorf("%s: %q", arg, got)
		}
	}

	for _, want := range []string{"7", "126"} {
		write(t, w.dir+"/fail-run", want+"\nbd said no")
		code, out, errb := script(w.args("bd", "--changes", "--", "--json", "close", "bd-1"), "")
		if want != strconv.Itoa(code) || out != "" || errb != "bd said no\n" {
			t.Errorf("code %d, out %q, err %q, want %s", code, out, errb, want)
		}
		if !w.has("not-sent") {
			t.Errorf("%s: no mark", want)
		}
		if err := os.Remove(w.state + "/not-sent"); err != nil {
			t.Error(err)
		}
	}
	if err := os.Remove(w.dir + "/fail-run"); err != nil {
		t.Fatal(err)
	}
	w.runs(t)

	// The mark is there before the container starts, the lock is shared while it runs, and the mark is made again.
	write(t, w.dir+"/wait-run", "1s")
	done := make(chan int, 1)
	go func() {
		code, _, _ := script(w.args("bd", "--changes", "--", "--json", "list"), "")
		done <- code
	}()
	if w.started(t, `"list"`) {
		if !w.has("not-sent") {
			t.Error("no mark while bd runs")
		}
		if !w.locked(t, syscall.LOCK_EX) || w.locked(t, syscall.LOCK_SH) {
			t.Error("the lock is not held shared")
		}
		if err := os.Remove(w.state + "/not-sent"); err != nil {
			t.Error(err)
		}
	}
	if code := <-done; code != 0 || !w.has("not-sent") {
		t.Errorf("code %d, mark after %v", code, w.has("not-sent"))
	}
	if w.locked(t, syscall.LOCK_EX) {
		t.Error("the lock is still held")
	}

	// A signal to the program ends podman, and the program still removes the container and makes the mark.
	write(t, w.dir+"/wait-run", "20s")
	w.runs(t)
	cmd := exec.Command(bin, w.args("bd", "--changes", "--", "--json", "list")...) //nolint:gosec // built above
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if w.started(t, `"list"`) {
		if err := os.Remove(w.state + "/not-sent"); err != nil {
			t.Error(err)
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	_ = cmd.Wait()
	calls, err := os.ReadFile(w.dir + "/calls.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if code := cmd.ProcessState.ExitCode(); code != 143 || !strings.Contains(string(calls), `["rm","-f"`) || !w.has("not-sent") {
		t.Errorf("code %d, mark %v, calls %s", code, w.has("not-sent"), calls)
	}
}

// A signal to sync ends its container before the lock is free.
func TestScriptSyncEndedByASignal(t *testing.T) {
	bin := built(t)
	w := newWorld(t)
	w.db(t, map[string]any{"pull": map[string]any{"wait": "20s"}})
	write(t, w.dir+"/wait-rm", "1s")
	cmd := exec.Command(bin, w.args("sync")...) //nolint:gosec // built above
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if !w.started(t, `"pull"`) {
		_ = cmd.Process.Kill()
		return
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if w.started(t, `["rm","-f"`) && !w.locked(t, syscall.LOCK_EX) {
		t.Error("the lock is free before the container is removed")
	}
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 143 || !strings.HasPrefix(errb.String(), "not synced: a signal ended the sync") {
		t.Errorf("code %d, err %q", code, errb.String())
	}
	if w.locked(t, syscall.LOCK_EX) || strings.Contains(string(errb.Bytes()), "could not be removed") {
		t.Errorf("err %q", errb.String())
	}
}

func TestScriptSync(t *testing.T) {
	w := newWorld(t)
	ran := func(t *testing.T) []string {
		t.Helper()
		var out []string
		for _, run := range w.runs(t) {
			shape := "plain: "
			if slices.Contains(run, "SSH_AUTH_SOCK=/agent.sock") {
				shape = "sync: "
			}
			out = append(out, shape+bdArgs(run))
		}
		return out
	}
	all := []string{"plain: --json dolt remote list", "sync: dolt pull", "sync: dolt push"}
	sync := func(rest ...string) (int, string, string) { return script(w.args("sync", rest...), "") }

	if err := os.MkdirAll(w.state, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, w.state+"/not-sent", "")
	write(t, w.state+"/held", "")
	code, out, errb := sync()
	if code != 0 || out != "" || errb != "" {
		t.Fatalf("code %d, out %q, err %q", code, out, errb)
	}
	if got := ran(t); !slices.Equal(got, all) {
		t.Errorf("containers %q", got)
	}
	if w.has("not-sent") || w.has("sending") || !w.has("held") || !w.has("last-pull") || !w.has("last-sync") {
		t.Errorf("not the files of a sync")
	}
	if code, _, _ := sync(); code != 0 || !slices.Equal(ran(t), all) {
		t.Error("a sync with nothing marked does not pull and push")
	}

	// fails wants a sync to give up with one line, to leave the lock free and the mark there.
	fails := func(t *testing.T, line string, rest ...string) {
		t.Helper()
		write(t, w.state+"/not-sent", "")
		code, out, errb := sync(rest...)
		if code != 1 || out != "" || errb != "not synced: "+line+"\n" {
			t.Errorf("code %d, out %q, err %q\nwant %q", code, out, errb, line)
		}
		if !w.has("not-sent") && !w.has("sending") {
			t.Error("the mark is gone")
		}
	}
	down := map[string]any{"code": 1, "say": "Error: the remote hung up"}
	w.db(t, map[string]any{"pull": down})
	fails(t, "the pull failed: the remote hung up")
	if got := ran(t); !slices.Equal(got, all[:2]) {
		t.Errorf("containers %q", got)
	}
	w.db(t, map[string]any{"pull": map[string]any{"code": 1, "say": "Error: merge conflict in issues"}})
	fails(t, "this machine's copy and the tracker's disagree, so a person must decide: merge conflict in issues")
	w.db(t, map[string]any{"pull": map[string]any{}, "push": down})
	fails(t, "the push failed: the remote hung up")
	w.db(t, map[string]any{"push": map[string]any{}})
	w.runs(t)

	// A change that runs holds the lock shared.
	f, err := os.OpenFile(w.state+"/lock", os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil { //nolint:gosec // a descriptor
		t.Fatal(err)
	}
	fails(t, "another command of the tracker is still running", "--wait", "0")
	if got := ran(t); len(got) != 0 {
		t.Errorf("containers %q", got)
	}
	_ = f.Close()

	beads.StepLimit = time.Second
	for _, step := range []string{"pull", "push"} {
		w.db(t, map[string]any{step: map[string]any{"wait": "20s"}})
		start := time.Now()
		fails(t, "the "+step+" did not end in time")
		if d := time.Since(start); d > 8*time.Second {
			t.Errorf("%s took %s", step, d)
		}
		calls, err := os.ReadFile(w.dir + "/calls.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(calls), `["rm","-f"`) || w.locked(t, syscall.LOCK_EX) {
			t.Errorf("%s: the container is not removed or the lock is held", step)
		}
		w.db(t, map[string]any{step: map[string]any{}})
		w.runs(t)
	}
	beads.StepLimit = time.Minute

	// The mark of a command that runs beside a sync is there after both have ended, whichever ends last.
	for name, tc := range map[string]struct {
		push, command string
	}{
		"the sync ends last":    {"3s", "0s"},
		"the command ends last": {"300ms", "3s"},
	} {
		t.Run(name, func(t *testing.T) {
			w.db(t, map[string]any{"push": map[string]any{"wait": tc.push}})
			write(t, w.dir+"/wait-run", tc.command)
			write(t, w.dir+"/on", "create")
			defer func() {
				_ = os.Remove(w.dir + "/wait-run")
				_ = os.Remove(w.dir + "/on")
				w.db(t, map[string]any{"push": map[string]any{}})
				w.runs(t)
			}()
			synced := make(chan int, 1)
			go func() {
				code, _, _ := sync()
				synced <- code
			}()
			if !w.started(t, `"push"`) {
				return
			}
			code, _, errb := script(w.args("bd", "--changes", "--wait", "0", "--", "--json", "create", "--title=t"), "")
			if code != 0 || <-synced != 0 {
				t.Fatalf("code %d, %q", code, errb)
			}
			if !w.has("not-sent") {
				t.Error("no mark is there")
			}
		})
	}
}

func TestScriptBootstrap(t *testing.T) {
	w := newWorld(t)
	boot := func() (int, string, string) { return script(w.args("bootstrap"), "") }
	// empty is a scope folder that holds nothing, and no state.
	empty := func(t *testing.T) {
		t.Helper()
		for _, d := range []string{w.scope, w.home + "/.local"} {
			if err := os.RemoveAll(d); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(w.scope, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	held := func(t *testing.T) []string {
		t.Helper()
		found, err := os.ReadDir(w.scope)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range found {
			names = append(names, e.Name())
		}
		return names
	}
	remoteOf := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(w.scope + "/.beads/config.yaml")
		if err != nil {
			t.Fatal(err)
		}
		_, quoted, _ := strings.Cut(strings.TrimSpace(string(data)), "sync:\n  remote: ")
		var url string
		if err := json.Unmarshal([]byte(quoted), &url); err != nil {
			t.Fatalf("%q: %v", data, err)
		}
		return url
	}

	for _, url := range []string{testRemote, testRemote + ":c", testRemote + "<e>&"} {
		empty(t)
		w.sets[5] = "remote=" + url
		if code, out, errb := boot(); code != 0 || out != "" {
			t.Fatalf("%q: code %d, out %q, err %q", url, code, out, errb)
		}
		got := w.runs(t)
		// The clone, then the question which remotes the copy has, with no network.
		if len(got) != 2 || bdArgs(got[0]) != "bootstrap --yes" || !slices.Contains(got[0], "SSH_AUTH_SOCK=/agent.sock") ||
			slices.Contains(got[0], "--network") || bdArgs(got[1]) != "--json dolt remote list" || !slices.Contains(got[1], "--network") {
			t.Fatalf("containers %q", got)
		}
		// A bootstrap that is killed cannot remove its container, which has the agent's socket.
		if i := slices.Index(got[0], "--timeout"); i < 0 || got[0][i+1] != "600" {
			t.Errorf("no limit of 600 seconds: %q", got[0])
		}
		mount := got[0][slices.Index(got[0], "-w")-1]
		if !strings.HasPrefix(mount, w.scope+"/.bootstrap-") {
			t.Errorf("the container has %s", mount)
		}
		if !slices.Equal(held(t), []string{".beads"}) || !w.has("last-pull") || !w.has("last-sync") {
			t.Errorf("the folder holds %v", held(t))
		}
		if remoteOf(t) != url {
			t.Errorf("the remote reads %q, want %q", remoteOf(t), url)
		}
	}
	w.sets[5] = "remote=" + testRemote

	// What a killed bootstrap left is removed, and nothing that only looks like it.
	empty(t)
	outside := t.TempDir()
	write(t, outside+"/keep", "")
	for _, d := range []string{"/.bootstrap-123/.beads", "/.bootstrap-mine"} {
		if err := os.MkdirAll(w.scope+d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, w.scope+"/.bootstrap-789", "")
	if err := os.Symlink(outside, w.scope+"/.bootstrap-456"); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := boot(); code != 0 {
		t.Fatalf("code %d, %q", code, errb)
	}
	if got := held(t); !slices.Equal(got, []string{".beads", ".bootstrap-456", ".bootstrap-789", ".bootstrap-mine"}) {
		t.Errorf("the folder holds %v", got)
	}
	if _, err := os.Stat(outside + "/keep"); err != nil {
		t.Error("a link was followed")
	}
	if err := os.Mkdir(w.scope+"/.bootstrap-321", 0o700); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := script(w.args("sync"), ""); code != 0 || slices.Contains(held(t), ".bootstrap-321") {
		t.Errorf("a sync left it: code %d, %q", code, errb)
	}
	w.runs(t)

	// The engine ends the container at the limit, and one line says that it was the limit.
	empty(t)
	old := beads.BootstrapLimit
	beads.BootstrapLimit = time.Second
	write(t, w.dir+"/wait-run", "1100ms")
	write(t, w.dir+"/fail-run", "255\nError: the container is gone")
	const stopped = "bifrost-beads: the engine stopped bootstrap at its limit of 1s, and the scope folder is as it was"
	if code, _, errb := boot(); code != 255 || !strings.Contains(errb, stopped) || len(held(t)) != 0 {
		t.Errorf("code %d, err %q, folder %v", code, errb, held(t))
	}
	if err := os.Remove(w.dir + "/wait-run"); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := boot(); code != 255 || strings.Contains(errb, "limit") {
		t.Errorf("a failure before the limit: code %d, err %q", code, errb)
	}
	if err := os.Remove(w.dir + "/fail-run"); err != nil {
		t.Fatal(err)
	}
	beads.BootstrapLimit = old
	w.runs(t)

	// A copy that a sync would not run with is never moved into place.
	for how, want := range map[string]string{
		"remote":     "the database's remote is not the one that the setting remote names",
		"write .env": ".beads/.env is there",
		"write embeddeddolt/beads/.dolt/git-remote-cache/a/repo.git/commondir": "the git cache of the database is not as git writes it",
	} {
		empty(t)
		write(t, w.dir+"/bootstrap", how)
		code, _, errb := boot()
		if code != 125 || !strings.Contains(errb, want) || !strings.Contains(errb, "the scope folder is as it was") {
			t.Errorf("%s: code %d, err %q", how, code, errb)
		}
		if len(held(t)) != 0 || w.has("last-sync") {
			t.Errorf("%s: the folder holds %v", how, held(t))
		}
		if err := os.Remove(w.dir + "/bootstrap"); err != nil {
			t.Fatal(err)
		}
		w.runs(t)
	}
	empty(t)
	if code, _, errb := boot(); code != 0 {
		t.Fatalf("code %d, %q", code, errb)
	}
	w.runs(t)

	// A folder that has a .beads is refused.
	code, out, errb := boot()
	if code != 120 || out != "" || !strings.HasPrefix(errb, "bifrost-beads: ") || strings.Count(errb, "\n") != 1 {
		t.Errorf("code %d, out %q, err %q", code, out, errb)
	}
	if got := w.runs(t); len(got) != 0 {
		t.Errorf("containers %q", got)
	}

	for how, want := range map[string]struct {
		code int
		err  string
	}{
		"fail":  {1, "Error: could not clone\n"},
		"empty": {125, "bifrost-beads: bd made no database, and the scope folder is as it was\n"},
	} {
		empty(t)
		write(t, w.dir+"/bootstrap", how)
		code, _, errb := boot()
		if code != want.code || errb != want.err {
			t.Errorf("%s: code %d, err %q", how, code, errb)
		}
		if len(held(t)) != 0 || w.has("last-pull") || w.has("last-sync") {
			t.Errorf("%s: the folder holds %v", how, held(t))
		}
		if err := os.Remove(w.dir + "/bootstrap"); err != nil {
			t.Fatal(err)
		}
		if code, _, errb := boot(); code != 0 {
			t.Errorf("%s, again: code %d, err %q", how, code, errb)
		}
		w.runs(t)
	}
}

// oneRefusal wants a refusal of the program itself before anything started: exit code 120, one line that holds want, and no container.
func (w *world) oneRefusal(t *testing.T, args []string, want string) {
	t.Helper()
	code, out, errb := script(args, "")
	if code != 120 || out != "" || !strings.HasPrefix(errb, "bifrost-beads: ") || strings.Count(errb, "\n") != 1 ||
		!strings.Contains(errb, want) {
		t.Errorf("%q: code %d, out %q, err %q, want %q", args, code, out, errb, want)
	}
	if got := w.runs(t); len(got) != 0 {
		t.Errorf("%q: containers %q", args, got)
	}
}

func TestScriptStatus(t *testing.T) {
	w := newWorld(t)
	status := func(t *testing.T, want ...string) {
		t.Helper()
		code, out, errb := script(w.args("status"), "")
		if code != 0 || errb != "" || out != strings.Join(want, "\n")+"\n" {
			t.Errorf("code %d, err %q, out %q\nwant %q", code, errb, out, want)
		}
		if got := w.runs(t); len(got) != 0 {
			t.Errorf("containers %q", got)
		}
	}
	mark := func(t *testing.T, flags ...string) {
		t.Helper()
		if code, out, errb := script(w.args("mark", flags...), ""); code != 0 || out != "" || errb != "" {
			t.Errorf("mark %q: code %d, out %q, err %q", flags, code, out, errb)
		}
	}
	status(t, "last pull: never", "last sync: never", "unsent change: no")
	mark(t)
	if !w.has("not-sent") {
		t.Error("no mark")
	}
	status(t, "last pull: never", "last sync: never", "unsent change: yes")
	if err := os.Remove(w.state + "/not-sent"); err != nil {
		t.Fatal(err)
	}
	mark(t, "--release")
	if w.has("not-sent") {
		t.Error("a release with no held made the mark")
	}
	mark(t, "--hold")
	if !w.has("held") || w.has("not-sent") {
		t.Error("not held alone")
	}
	write(t, w.state+"/last-pull", "2030-01-01T13:58:00+02:00\n")
	write(t, w.state+"/last-sync", "gibberish\n")
	status(t, "last pull: 2030-01-01T11:58:00Z", "last sync: not known", "unsent change: held, edits may be unsent")
	write(t, w.state+"/sending", "")
	status(t, "last pull: 2030-01-01T11:58:00Z", "last sync: not known", "unsent change: yes, and held")
	mark(t, "--release")
	if w.has("held") || !w.has("not-sent") {
		t.Error("a release did not leave the mark")
	}
	w.oneRefusal(t, w.args("mark", "--hold", "--release"), "not both")

	// A last sync that lies ahead is none that can be told.
	write(t, w.state+"/last-sync", "2999-01-01T00:00:00Z\n")
	status(t, "last pull: 2030-01-01T11:58:00Z", "last sync: not known", "unsent change: yes")

	// hold and release wait for each other.
	f, err := os.OpenFile(w.state+"/held-lock", os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the state folder of the test
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--hold", "--release"} {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor
			t.Fatal(err)
		}
		before := w.has("held")
		done := make(chan struct{})
		go func() {
			defer close(done)
			mark(t, flag)
		}()
		time.Sleep(300 * time.Millisecond)
		if w.has("held") != before {
			t.Errorf("%s did not wait", flag)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil { //nolint:gosec // a descriptor
			t.Fatal(err)
		}
		<-done
		if w.has("held") == before {
			t.Errorf("%s did nothing", flag)
		}
	}
	_ = f.Close()

	// A scope folder that is not there is a mistake, not a tracker with no change.
	if err := os.RemoveAll(w.scope); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"status", "mark"} {
		w.oneRefusal(t, w.args(command), "the scope folder "+w.scope+" is not there")
	}
}

func TestScriptRefusals(t *testing.T) {
	w := newWorld(t)
	w.db(t, map[string]any{"plain": true})
	list := []string{"--", "--json", "list"}
	for _, args := range [][]string{
		{"pull"},
		{"bd", "--scope", w.scope, "list"},
		w.args("bd", "--"),
		w.args("bd", "--wait", "-1", "--", "list"),
		w.args("bd", "--nope", "--", "list"),
		w.args("sync", "now"),
		w.args("status", "--changes"),
		w.args("bd", append([]string{"--set", "run=host"}, list...)...),
		w.args("bd", append([]string{"--set", "colour"}, list...)...),
	} {
		w.oneRefusal(t, args, "")
	}

	for _, args := range [][]string{
		{"dolt", "push"}, {"--json", "dolt", "push"}, {"--actor", "me", "dolt", "--json", "pull"}, {"dolt", "-v", "push"},
		{"sync"}, {"--json", "sync"}, {"dolt", "--actor", "me", "pull"}, {"dolt", "-C", "/x", "push"}, {"dolt", "--db", "x", "push"},
		{"--actor", "dolt", "dolt", "push"}, {"-C/x", "--format=json", "dolt", "push"}, {"federation", "sync"},
		{"federation", "--database", "x", "sync"}, {"federation"}, {"--json", "federation", "status"},
		{"dolt", "remote", "reset-data", "origin"}, {"dolt", "--quiet", "remote", "reset-data"},
	} {
		w.oneRefusal(t, w.args("bd", append([]string{"--"}, args...)...), "bifrost-beads sync")
	}
	// bd's own bootstrap reaches the remote too, outside the lock and the checks.
	for _, args := range [][]string{{"bootstrap"}, {"--json", "bootstrap", "--yes"}} {
		w.oneRefusal(t, w.args("bd", append([]string{"--"}, args...)...), "bootstrap runs outside the lock here; use bifrost-beads bootstrap")
	}
	for _, args := range [][]string{{"--nope", "list"}, {"dolt", "--nope", "push"}, {"-qv", "sync"}, {"--", "dolt", "push"}} {
		w.oneRefusal(t, w.args("bd", append([]string{"--"}, args...)...), "put it after the command")
	}
	for _, args := range [][]string{
		{"create", "dolt push"}, {"create", "dolt", "push"}, {"dolt", "remote", "list"}, {"--json", "create", "dolt", "push"},
		{"--actor", "sync", "list"}, {"--db", "dolt", "show", "push"}, {"list", "--nope"}, {"init", "--remote", testRemote},
	} {
		code, _, errb := script(w.args("bd", append([]string{"--"}, args...)...), "")
		if got := w.runs(t); len(got) != 1 {
			t.Errorf("%q: code %d, err %q, containers %q", args, code, errb, got)
		}
	}

	// The engine is the one that CONTAINER_HOST names, and podman picks none of its own.
	host := os.Getenv("CONTAINER_HOST")
	t.Setenv("CONTAINER_HOST", "")
	w.oneRefusal(t, w.args("bd", list...), "CONTAINER_HOST")
	t.Setenv("CONTAINER_HOST", host)

	write(t, w.dir+"/image", "another")
	w.oneRefusal(t, w.args("bd", list...), "the image "+testImage+" is missing")
	w.oneRefusal(t, w.args("sync"), "the image "+testImage+" is missing")
	write(t, w.dir+"/image", testImage)

	write(t, w.dir+"/keys", "")
	w.oneRefusal(t, w.args("sync"), "the SSH agent")
	write(t, w.dir+"/keys", "256 "+testPrint+" a test key (ED25519)\n")

	// What a sync does not run with is refused before the pull.
	write(t, w.scope+"/.beads/.env", "BD_X=1\n")
	code, _, errb := script(w.args("sync"), "")
	if code != 120 || !strings.Contains(errb, ".beads/.env is there") {
		t.Errorf("code %d, err %q", code, errb)
	}
	for _, run := range w.runs(t) {
		if slices.Contains(run, "SSH_AUTH_SOCK=/agent.sock") {
			t.Errorf("a sync ran: %q", bdArgs(run))
		}
	}
	if err := os.Remove(w.scope + "/.beads/.env"); err != nil {
		t.Fatal(err)
	}

	// An entry that does not sync has nothing to sync or to mark, and --changes does nothing there.
	w.sets = []string{"run=container", "image=" + testImage, "name=oj", "actor=ada", "sync=no"}
	for _, command := range []string{"sync", "mark", "bootstrap"} {
		w.oneRefusal(t, w.args(command), "sync")
	}
	code, _, errb = script(w.args("bd", "--changes", "--", "create", "x"), "")
	if code != 0 || w.has("not-sent") {
		t.Errorf("code %d, err %q, mark %v", code, errb, w.has("not-sent"))
	}
}

// The command lines that the company's script sends, with its settings.
func TestTheCompanysCommandLines(t *testing.T) {
	w := newWorld(t)
	w.sets = []string{
		"run=container", "image=" + testImage, "name=ouroboric-beads", "actor=agent",
		"socket=" + w.root + "/agent.sock", "remote=" + testRemote, "fingerprint=" + testPrint,
	}
	w.db(t, map[string]any{"plain": true})
	ok := func(t *testing.T, command string, rest ...string) {
		t.Helper()
		if code, _, errb := script(w.args(command, rest...), ""); code != 0 {
			t.Errorf("%s %q: code %d, err %q", command, rest, code, errb)
		}
	}
	ok(t, "bd", "--", "ready")
	ok(t, "bd", "--", "show", "bd-1")
	ok(t, "bd", "--changes", "--", "create", "A title")
	ok(t, "bd", "--changes", "--wait", "5", "--", "close", "bd-1")
	ok(t, "sync")
	ok(t, "sync", "--wait", "5")
	ok(t, "status")
	ok(t, "mark")
	ok(t, "mark", "--hold")
	ok(t, "mark", "--release")
	if err := os.RemoveAll(w.scope + "/.beads"); err != nil {
		t.Fatal(err)
	}
	ok(t, "bootstrap")
}

// What bd 1.4.2 says to a pull of a remote that holds no tracker data, of a git repository with no commit, and of a
// remote whose tracker is not the history of this database.
const (
	saysNoData   = "Error: fetch from origin/main: Error 1105: fetch failed: no branches found in remote 'origin'"
	saysNoCommit = `Error: fetch from origin/main: Error 1105: git remote has no branches: cannot push to "ssh://git@example.org/t.git"; initialize the repository with an initial branch/commit first`
	saysDiverged = "Error: merge origin/main: Error 1105: no common ancestor\n\nLocal and remote Dolt histories have diverged."
)

func TestScriptSyncFirst(t *testing.T) {
	const (
		noData   = "the pull failed: the remote holds no tracker data; if this tracker is new, bifrost-beads sync --first sends it; if not, check the setting remote"
		noCommit = "the pull failed: the remote is a Git repository with no commit; make its first commit, such as a README.md, then run bifrost-beads sync --first"
		holds    = "the remote already holds a tracker, so nothing was pushed; use bifrost-beads sync"
		another  = "the remote holds another tracker, so nothing was pushed; move this folder's .beads away and run bifrost-beads bootstrap"
	)
	w := newWorld(t)
	pushed := func(t *testing.T) bool {
		t.Helper()
		return slices.ContainsFunc(w.runs(t), func(run []string) bool { return bdArgs(run) == "dolt push" })
	}
	pulls := func(code int, say string) {
		w.db(t, map[string]any{"pull": map[string]any{"code": code, "say": say}})
	}
	sync := func(rest ...string) (int, string, string) { return script(w.args("sync", rest...), "") }
	fails := func(t *testing.T, line string, rest ...string) {
		t.Helper()
		code, out, errb := sync(rest...)
		if code != 1 || out != "" || errb != "not synced: "+line+"\n" {
			t.Errorf("code %d, out %q, err %q\nwant %q", code, out, errb, line)
		}
		if pushed(t) {
			t.Error("pushed")
		}
	}

	// A plain sync never decides that a remote is empty.
	pulls(1, saysNoData)
	fails(t, noData)
	pulls(1, saysNoCommit)
	fails(t, noCommit)
	fails(t, noCommit, "--first")

	// With --first, only that answer of the pull leads to a push.
	pulls(1, saysNoData)
	code, out, errb := sync("--first")
	if code != 0 || out != "" || errb != "" || !pushed(t) || !w.has("last-sync") || w.has("not-sent") {
		t.Errorf("code %d, out %q, err %q", code, out, errb)
	}
	pulls(0, "")
	fails(t, holds, "--first")
	pulls(1, saysDiverged)
	fails(t, another, "--first")
	fails(t, another)
	pulls(1, "Error: the remote hung up")
	fails(t, "the pull failed: the remote hung up", "--first")
	pulls(1, "Error: merge conflict in issues")
	fails(t, "this machine's copy and the tracker's disagree, so a person must decide: merge conflict in issues", "--first")

	// Only a whole line of bd's own says that a remote is empty: a server's error text with the same words does not.
	for name, say := range map[string]string{
		"after its own words":  "Error: fetch from origin/main: Error 1105: fatal: fetch failed: no branches found in remote 'origin'",
		"a line of the server": "Error: fetch from origin/main: Error 1105: fatal: the server says\n" + saysNoData,
		"more after it":        saysNoData + " (says the server)",
		"no commit, in a line": "Error: fetch from origin/main: Error 1105: fatal: git remote has no branches: cannot push",
	} {
		pulls(1, say)
		code, _, errb := sync("--first")
		if code != 1 || !strings.HasPrefix(errb, "not synced: the pull failed: fetch from ") || pushed(t) {
			t.Errorf("%s: code %d, err %q", name, code, errb)
		}
	}

	// The push of --first is marked before it starts, and the one who lost a race is told to run it again.
	_ = os.Remove(w.state + "/sending")
	_ = os.Remove(w.state + "/not-sent")
	w.db(t, map[string]any{"pull": map[string]any{"code": 1, "say": saysNoData}, "push": map[string]any{"code": 1, "say": "Error: the remote hung up"}})
	code, _, errb = sync("--first")
	if want := "not synced: the push failed: the remote hung up; run bifrost-beads sync --first again\n"; code != 1 || errb != want {
		t.Errorf("code %d, err %q, want %q", code, errb, want)
	}
	if !w.has("sending") && !w.has("not-sent") {
		t.Error("no mark after a push that failed")
	}
	w.runs(t)

	// What bd merged by itself is shown, cleaned, when the sync succeeds and when it does not.
	const notice = "Notice: auto-merged issue x\x1b[31m; see /home/ada/notes"
	const shown = "Notice: auto-merged issue x [31m; see [path]\n"
	w.db(t, map[string]any{"pull": map[string]any{"say": notice + "\nPull complete."}, "push": map[string]any{}})
	if code, out, errb = sync(); code != 0 || out != "" || errb != shown {
		t.Errorf("code %d, out %q, err %q", code, out, errb)
	}
	w.db(t, map[string]any{"push": map[string]any{"code": 1, "say": "Error: the remote hung up"}})
	if code, _, errb = sync(); code != 1 || errb != shown+"not synced: the push failed: the remote hung up\n" {
		t.Errorf("code %d, err %q", code, errb)
	}
	w.db(t, map[string]any{"pull": map[string]any{}, "push": map[string]any{}})
	w.runs(t)

	// The same checks as sync: another remote stops it before any pull.
	w.db(t, map[string]any{"pull": map[string]any{"code": 1, "say": saysNoData}, "remotes": []any{}})
	code, _, errb = sync("--first")
	if code != 120 || errb != "bifrost-beads: the database's remote is not the one that the setting remote names\n" || pushed(t) {
		t.Errorf("code %d, err %q", code, errb)
	}
	// The host way takes the same command.
	if err := os.Symlink(w.dir+"/inside-bd", w.dir+"/bd"); err != nil {
		t.Fatal(err)
	}
	w.db(t, map[string]any{"pull": map[string]any{"code": 1, "say": saysNoData}, "remotes": []any{map[string]string{"name": "origin", "url": testRemote}}})
	host := []string{"sync", "--scope", w.scope, "--set", "run=host", "--set", "sync=yes", "--set", "remote=" + testRemote}
	for _, first := range []bool{false, true} {
		args, want := host, "not synced: "+noData+"\n"
		if first {
			args, want = append(args, "--first"), ""
		}
		if _, _, errb := script(args, ""); errb != want {
			t.Errorf("first %v: err %q, want %q", first, errb, want)
		}
	}

	w.oneRefusal(t, w.args("status", "--first"), "flag provided but not defined: -first")
}

func TestScriptVersion(t *testing.T) {
	w := newWorld(t)
	// It needs no scope folder, no setting and no engine, and reads no input.
	t.Setenv("CONTAINER_HOST", "")
	t.Setenv("HOME", "")
	var out, errb bytes.Buffer
	code := beads.Script([]string{"version"}, iotest.ErrReader(errors.New("standard input was read")), &out, &errb)
	if code != 0 || out.String() != "bifrost-beads 2\n" || errb.String() != "" {
		t.Errorf("code %d, out %q, err %q", code, out.String(), errb.String())
	}
	if got := w.runs(t); len(got) != 0 {
		t.Errorf("containers %q", got)
	}
	w.oneRefusal(t, []string{"version", "x"}, "version takes no argument")
}

func TestScriptBdLimit(t *testing.T) {
	const ended = "bifrost-beads: bd ran past its limit of 1 s and was ended; what it changed may stand\n"
	w := newWorld(t)
	bd := func(limit string, args ...string) (int, string, time.Duration) {
		start := time.Now()
		code, _, errb := script(w.args("bd", append([]string{"--limit", limit, "--"}, args...)...), "")
		return code, errb, time.Since(start)
	}
	calls := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(w.dir + "/calls.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	// Within the limit nothing differs, and the engine gets the limit too.
	code, errb, _ := bd("30", "--json", "list")
	if code != 0 || errb != "" {
		t.Fatalf("code %d, err %q", code, errb)
	}
	if got := w.runs(t); len(got) != 1 || got[0][slices.Index(got[0], "--timeout")+1] != "30" {
		t.Errorf("containers %q", got)
	}
	code, _, _ = script(w.args("bd", "--", "--json", "list"), "")
	if got := w.runs(t); code != 0 || len(got) != 1 || slices.Contains(got[0], "--timeout") {
		t.Errorf("with no --limit: code %d, containers %q", code, got)
	}

	// The program ends the command and removes the container.
	write(t, w.dir+"/wait-run", "20s")
	code, errb, took := bd("1", "list")
	if code != 124 || errb != ended || took > 8*time.Second {
		t.Errorf("code %d, err %q, took %s", code, errb, took)
	}
	if got := calls(t); !strings.Contains(got, `["rm","-f","-t","0","oj-bd-`) {
		t.Errorf("no container removed: %s", got)
	}
	w.runs(t)

	// The engine ends it first: the code says the limit, not the engine's own.
	write(t, w.dir+"/wait-run", "1100ms")
	write(t, w.dir+"/fail-run", "137\n")
	if code, errb, _ := bd("1", "list"); code != 124 || errb != ended {
		t.Errorf("code %d, err %q", code, errb)
	}
	// A failure before the limit is bd's own.
	if err := os.Remove(w.dir + "/wait-run"); err != nil {
		t.Fatal(err)
	}
	if code, errb, _ := bd("30", "list"); code != 137 || strings.Contains(errb, "limit") {
		t.Errorf("code %d, err %q", code, errb)
	}
	if err := os.Remove(w.dir + "/fail-run"); err != nil {
		t.Fatal(err)
	}
	w.runs(t)

	// The host way ends bd and all that it started.
	if err := os.Symlink(w.dir+"/inside-bd", w.dir+"/bd"); err != nil {
		t.Fatal(err)
	}
	w.db(t, map[string]any{"waits": map[string]string{"list": "20s"}})
	start := time.Now()
	code, _, errb = script([]string{"bd", "--scope", w.scope, "--limit", "1", "--", "--json", "list"}, "")
	if took := time.Since(start); code != 124 || errb != ended || took > 8*time.Second {
		t.Errorf("host: code %d, err %q, took %s", code, errb, took)
	}

	w.oneRefusal(t, w.args("bd", "--limit", "-1", "--", "list"), "--limit takes a number of seconds")
	w.oneRefusal(t, w.args("sync", "--limit", "1"), "flag provided but not defined: -limit")
}

// A refusal before anything started has a code of its own; a failure after something started has podman's.
func TestScriptTellsARefusalFromAFailure(t *testing.T) {
	w := newWorld(t)
	list := w.args("bd", "--", "list")
	write(t, w.dir+"/image", "other")
	w.oneRefusal(t, list, "is missing")
	write(t, w.dir+"/image", testImage)
	write(t, w.dir+"/fail-run", "125\nError: the engine did not start it")
	if code, _, errb := script(list, ""); code != 125 || strings.HasPrefix(errb, "bifrost-beads: ") {
		t.Errorf("podman's own failure: code %d, err %q", code, errb)
	}
}

// removals is how often a container was asked to be removed.
func (w *world) removals(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(w.dir + "/calls.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), `["rm","-f","-t","0","oj-bd-`)
}

// At the limit only podman is ended, and the container is removed after that: one that was just starting would else
// outlive the removal.
func TestScriptBdLimitRemovesAfterPodmanEnded(t *testing.T) {
	for name, tc := range map[string]struct {
		none     string
		removals int
	}{"the container is there": {"0", 1}, "no container yet at the first look": {"1", 2}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			write(t, w.dir+"/wait-run", "20s")
			write(t, w.dir+"/rm-none", tc.none)
			start := time.Now()
			code, _, errb := script(w.args("bd", "--limit", "1", "--", "list"), "")
			took := time.Since(start)
			if code != 124 || strings.Count(errb, "\n") != 1 {
				t.Errorf("code %d, err %q", code, errb)
			}
			if _, err := os.Stat(w.dir + "/rm-while-running"); err == nil {
				t.Error("the container was removed while podman still ran")
			}
			if got := w.removals(t); got != tc.removals {
				t.Errorf("%d removals, want %d", got, tc.removals)
			}
			if tc.removals > 1 && took < 1400*time.Millisecond {
				t.Errorf("the second look came after %s in all", took)
			}
		})
	}
}

// A group of its own would put bd behind the terminal, where it cannot read what a person types.
func TestScriptBdLimitOnTheHostAndTheTerminal(t *testing.T) {
	w := newWorld(t)
	write(t, w.dir+"/bd", "#!/bin/sh\nread -r a b c d group rest </proc/$$/stat\necho \"$group\"\n")
	if err := os.Chmod(w.dir+"/bd", 0o700); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	t.Setenv("PATH", w.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	group := func(t *testing.T, in io.Reader) string {
		t.Helper()
		var out, errb bytes.Buffer
		code := beads.Script([]string{"bd", "--scope", w.scope, "--limit", "30", "--", "create", "-"}, in, &out, &errb)
		if code != 0 {
			t.Fatalf("code %d, %q", code, errb.String())
		}
		return strings.TrimSpace(out.String())
	}
	ours := strconv.Itoa(syscall.Getpgrp())
	if got := group(t, strings.NewReader("")); got == ours {
		t.Errorf("with no terminal bd is in our group %s, so the limit could not end what it starts", got)
	}
	if got := group(t, terminal(t)); got != ours {
		t.Errorf("with a terminal bd is in the group %s, not ours %s", got, ours)
	}
}

// terminal is the far end of a new pseudo-terminal, with the end of input already typed.
func terminal(t *testing.T) *os.File {
	t.Helper()
	near, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo-terminal here:", err)
	}
	t.Cleanup(func() { _ = near.Close() })
	var unlock, number int32
	for _, call := range []struct {
		request uintptr
		value   *int32
	}{{syscall.TIOCSPTLCK, &unlock}, {syscall.TIOCGPTN, &number}} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, near.Fd(), call.request, uintptr(unsafe.Pointer(call.value))); errno != 0 { //nolint:gosec // the ioctls of a pseudo-terminal
			t.Skip("no pseudo-terminal here:", errno)
		}
	}
	far, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(number)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = far.Close() })
	if _, err := near.WriteString("\x04"); err != nil {
		t.Fatal(err)
	}
	return far
}

func TestScriptBdLimitOfMoreThanADay(t *testing.T) {
	w := newWorld(t)
	if code, _, errb := script(w.args("bd", "--limit", "86400", "--", "--json", "list"), ""); code != 0 {
		t.Errorf("a day: code %d, err %q", code, errb)
	}
	w.runs(t)
	for _, limit := range []string{"86401", "9999999999"} {
		w.oneRefusal(t, w.args("bd", "--limit", limit, "--", "list"), "--limit takes a number of seconds, at most a day (86400)")
	}
}
