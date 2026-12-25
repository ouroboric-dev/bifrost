// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ouroboric-dev/gungnir"
)

type podmanCall struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
}

// fakeEngine builds a folder for PATH that holds the fake podman, with the test image in it; the fake bd that it starts,
// which is not named bd; and nothing else.
func fakeEngine(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	buildEngine(t, dir)
	return dir
}

func buildEngine(t *testing.T, dir string) {
	t.Helper()
	for name, pkg := range map[string]string{"podman": "./internal/fakepodman", "inside-bd": "./internal/fakebd"} {
		out, err := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(dir, name), pkg).CombinedOutput() //nolint:gosec // builds a fake from a fixed path
		if err != nil {
			t.Fatalf("building %s: %v\n%s", name, err, out)
		}
	}
	tell(t, dir, "image", testImage)
}

func tell(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func podmanCalls(t *testing.T, dir string) []podmanCall {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "calls.jsonl")) //nolint:gosec // beside the fake
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var calls []podmanCall
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var c podmanCall
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, c)
	}
	return calls
}

func forget(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, "calls.jsonl")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func runs(calls []podmanCall) []podmanCall {
	var out []podmanCall
	for _, c := range calls {
		if c.Args[0] == "run" {
			out = append(out, c)
		}
	}
	return out
}

// readCallsIfAny is readCalls for a scope that may be no folder at all.
func readCallsIfAny(t *testing.T, scope string) []fakeCall {
	t.Helper()
	if _, err := os.Stat(filepath.Join(scope, ".beads", "fakebd-calls.jsonl")); err != nil {
		return nil
	}
	return readCalls(t, scope)
}

func TestContainerArguments(t *testing.T) {
	s := settings{container: true, image: testImage, name: "word", actor: "Ada the agent", socket: "/run/a.sock"}
	head := []string{"run", "--rm"}
	limited := []string{
		"--name", "word-bd-1", "--cpus", "1", "--memory", "1g", "--userns=keep-id", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pull=never",
	}
	vars := []string{
		"-e", "HOME=/tmp", "-e", "BEADS_DIR=/data/.beads", "-e", "BEADS_ACTOR=Ada the agent", "-e", "BD_DISABLE_METRICS=1",
		"-e", "BD_NON_INTERACTIVE=1",
	}
	tail := []string{"-v", "/srv/t:/data:z", "-w", "/data", "--entrypoint", "bd", testImage, "--json", "list"}
	offline := []string{"--network", "none"}
	online := []string{
		"-v", "/run/a.sock:/agent.sock", "-e", "SSH_AUTH_SOCK=/agent.sock",
		"-e", "GIT_SSH_COMMAND=ssh -o ControlMaster=auto -o ControlPath=/tmp/cm-%C -o ControlPersist=60",
	}
	for _, tc := range []struct {
		sh    shape
		stdin bool
		want  []string
	}{
		{plain, false, slices.Concat(head, limited, offline, vars, tail)},
		{syncing, false, slices.Concat(head, limited, online, vars, tail)},
		{plain, true, slices.Concat(head, []string{"-i"}, limited, offline, vars, tail)},
		{syncing, true, slices.Concat(head, []string{"-i"}, limited, online, vars, tail)},
	} {
		got := containerArgs(s, "/srv/t", tc.sh, "word-bd-1", tc.stdin, []string{"--json", "list"})
		if !slices.Equal(got, tc.want) {
			t.Errorf("shape %d, stdin %t:\n got %q\nwant %q", tc.sh, tc.stdin, got, tc.want)
		}
	}
}

// The containers of a request have the arguments of the plain shape, each a name of its own.
func TestContainerOfARequest(t *testing.T) {
	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	root, _, scope := places(t)
	link(t, scope, root+"/link")
	in := with(plainContainer(), "name", "word", "actor", "ada")
	var names []string
	for range 2 {
		ans := Handle(gungnir.TrackerRequest{Version: 2, Op: gungnir.TrackerOpList, States: []string{"open"}, Target: &gungnir.TrackerTarget{Scope: root + "/link", Settings: in}})
		if ans.Error != nil {
			t.Fatalf("list: %+v", ans.Error)
		}
	}
	calls := podmanCalls(t, dir)
	if len(calls) != 4 || !slices.Equal(calls[0].Args, []string{"image", "exists", testImage}) {
		t.Fatalf("calls %q", calls)
	}
	for _, c := range runs(calls) {
		i := slices.Index(c.Args, "--name") + 1
		names = append(names, c.Args[i])
		if !regexp.MustCompile(`^word-bd-[0-9a-f]{16}$`).MatchString(c.Args[i]) {
			t.Errorf("name %q", c.Args[i])
		}
		s := settings{container: true, image: testImage, name: "word", actor: "ada"}
		want := containerArgs(s, scope, plain, c.Args[i], false, []string{"--json", "list", "--all", "--limit", "0"})
		if !slices.Equal(c.Args, want) {
			t.Errorf("got %q\nwant %q", c.Args, want)
		}
	}
	if len(names) != 2 || names[0] == names[1] {
		t.Errorf("names %v", names)
	}
}

func every(scope string, in map[string]string) []gungnir.TrackerRequest {
	var out []gungnir.TrackerRequest
	for _, op := range []gungnir.TrackerOp{gungnir.TrackerOpGet, gungnir.TrackerOpList, gungnir.TrackerOpAdd, gungnir.TrackerOpUpdate, gungnir.TrackerOpDelete} {
		out = append(out, gungnir.TrackerRequest{
			Version: 2, Op: op, Key: "bd-1", ID: "x", Title: "t", State: "open", States: []string{"open"},
			Target: &gungnir.TrackerTarget{Scope: scope, Settings: in},
		})
	}
	return out
}

func TestContainerRefusals(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.checks = 500 * time.Millisecond

	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	_, _, scope := places(t)
	refuses := func(t *testing.T, scope, msg string) {
		t.Helper()
		for _, req := range every(scope, plainContainer()) {
			ans := Handle(req)
			if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable || ans.Error.Message != msg {
				t.Errorf("%s: got %+v, want unreachable %q", req.Op, ans.Error, msg)
			}
		}
		if got := runs(podmanCalls(t, dir)); len(got) != 0 {
			t.Errorf("a container started: %q", got)
		}
		forget(t, dir)
	}

	t.Run("no database", func(t *testing.T) {
		empty := filepath.Join(filepath.Dir(scope), "empty")
		mkdir(t, empty)
		none := filepath.Join(filepath.Dir(scope), "none")
		for _, s := range []string{empty, none} {
			refuses(t, s, "the scope folder "+s+" holds no .beads")
		}
	})
	t.Run("no image", func(t *testing.T) {
		tell(t, dir, "image", "localhost/other:1")
		defer tell(t, dir, "image", testImage)
		refuses(t, scope, "the image "+testImage+" is missing")
	})
	t.Run("no engine", func(t *testing.T) {
		tell(t, dir, "engine-down", "")
		defer func() { _ = os.Remove(filepath.Join(dir, "engine-down")) }()
		refuses(t, scope, "the container engine does not answer")
	})
	t.Run("an engine that hangs", func(t *testing.T) {
		tell(t, dir, "wait-image", "20s")
		defer func() { _ = os.Remove(filepath.Join(dir, "wait-image")) }()
		start := time.Now()
		refuses(t, scope, "the container engine does not answer")
		if d := time.Since(start); d > 12*time.Second {
			t.Errorf("took %s", d)
		}
	})
	t.Run("no podman", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		refuses(t, scope, "podman was not found on PATH")
	})
	// What podman says when it did not run bd is never read as what bd says about an issue.
	t.Run("podman fails", func(t *testing.T) {
		tell(t, dir, "fail-run", "125\nError: image not found")
		defer func() { _ = os.Remove(filepath.Join(dir, "fail-run")) }()
		for _, req := range every(scope, plainContainer()) {
			ans := Handle(req)
			if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable ||
				ans.Error.Message != "podman did not run bd: Error: image not found" {
				t.Errorf("%s: got %+v", req.Op, ans.Error)
			}
		}
		forget(t, dir)
	})
}

func TestALateContainerIsRemoved(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.work, limits.remove = 500*time.Millisecond, 500*time.Millisecond

	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	_, _, scope := places(t)
	tell(t, dir, "wait-run", "20s")

	removed := func(t *testing.T) string {
		t.Helper()
		calls := podmanCalls(t, dir)
		forget(t, dir)
		if got := runs(calls); len(got) != 1 {
			t.Fatalf("containers %q", got)
		}
		name := runs(calls)[0].Args[slices.Index(runs(calls)[0].Args, "--name")+1]
		last := calls[len(calls)-1].Args
		if !slices.Equal(last, []string{"rm", "-f", "-t", "0", name}) {
			t.Errorf("last call %q, want the removal of %s", last, name)
		}
		return name
	}

	for _, req := range every(scope, plainContainer()) {
		start := time.Now()
		ans := Handle(req)
		if d := time.Since(start); d > 8*time.Second {
			t.Errorf("%s: took %s", req.Op, d)
		}
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable ||
			ans.Error.Message != "bd did not answer in time; a change may have been made" {
			t.Errorf("%s: got %+v", req.Op, ans.Error)
		}
		removed(t)
	}

	t.Run("a removal that hangs", func(t *testing.T) {
		tell(t, dir, "wait-rm", "20s")
		start := time.Now()
		ans := Handle(every(scope, plainContainer())[1])
		if d := time.Since(start); d > 8*time.Second {
			t.Errorf("took %s", d)
		}
		name := removed(t)
		want := "bd did not answer in time; a change may have been made; the container " + name + " could not be removed"
		if ans.Error == nil || ans.Error.Message != want {
			t.Errorf("got %+v, want %q", ans.Error, want)
		}
	})
}

// The commands of one request share the time for the work.
func TestTheWorkShareIsOneForAllCommands(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.work = 1500 * time.Millisecond

	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	_, _, scope := places(t)
	tell(t, dir, "wait-run", "1s")
	ans := Handle(every(scope, plainContainer())[2]) // add: list, create, show
	if ans.Error == nil || ans.Error.Message != "bd did not answer in time; a change may have been made" {
		t.Fatalf("got %+v", ans.Error)
	}
	if got := len(runs(podmanCalls(t, dir))); got != 2 {
		t.Errorf("%d containers started", got)
	}
}

func TestPodmanGetsNoSecret(t *testing.T) {
	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	_, _, scope := places(t)
	allowed := map[string]string{
		"TMPDIR": t.TempDir(), "LANG": "C.UTF-8", "LANGUAGE": "en", "LC_ALL": "C.UTF-8", "LC_TIME": "C",
		"CONTAINER_HOST": "unix:///run/user/1000/podman/podman.sock",
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "LC_") {
			t.Setenv(name, "") // puts it back after the test
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	for k, v := range allowed {
		t.Setenv(k, v)
	}
	for _, k := range []string{
		"YGG_TRACKER_TOKEN", "SSH_AUTH_SOCK", "BEADS_DIR", "BD_ACTOR", "GIT_SSH_COMMAND", "AWS_SECRET_ACCESS_KEY",
		"CONTAINER_SSHKEY", "DOCKER_HOST", "XDG_STATE_HOME",
	} {
		t.Setenv(k, "not-for-podman")
	}
	for _, req := range every(scope, plainContainer()) {
		Handle(req)
	}
	calls := podmanCalls(t, dir)
	if len(calls) == 0 {
		t.Fatal("podman did not run")
	}
	want := []string{"CONTAINER_HOST", "HOME", "LANG", "LANGUAGE", "LC_ALL", "LC_TIME", "PATH", "TMPDIR"}
	for _, c := range calls {
		got := slices.DeleteFunc(slices.Clone(c.Env), func(n string) bool { return n == "PWD" })
		if !slices.Equal(got, want) {
			t.Errorf("%q: environment %v", c.Args[:2], got)
		}
	}
	for _, c := range readCalls(t, scope) {
		if c.HasToken || c.BeadsDir != filepath.Join(scope, ".beads") {
			t.Errorf("bd in the container: %+v", c)
		}
	}
}
