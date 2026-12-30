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
	"strconv"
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
		"--security-opt=no-new-privileges", "--pull=never", "--http-proxy=false", "--timeout", "7",
	}
	bdVars := []string{
		"-e", "GIT_DIR=/dev/null", "-e", "BD_NO_HOOKS=1", "-e", "BD_DISABLE_METRICS=1", "-e", "DOLT_METRICS_DISABLED=1",
		"-e", "GIT_CONFIG_COUNT=1", "-e", "GIT_CONFIG_KEY_0=core.hooksPath", "-e", "GIT_CONFIG_VALUE_0=/dev/null",
		"-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_ALLOW_PROTOCOL=ssh",
		"-e", "GIT_SSH_COMMAND=ssh -F /etc/ssh/ssh_config.d/00-ouroboric.conf", "-e", "DOLT_SSH_COMMAND=/bin/false",
	}
	vars := []string{
		"-e", "HOME=/tmp", "-e", "BEADS_DIR=/data/.beads", "-e", "BEADS_ACTOR=Ada the agent",
		"-e", "BD_NON_INTERACTIVE=1",
	}
	tail := []string{"-v", "/srv/t:/data:z", "-w", "/data", "--entrypoint", "bd", testImage, "--json", "list"}
	offline := append([]string{"--network", "none"}, bdVars...)
	online := append([]string{"-v", "/run/a.sock:/agent.sock", "-e", "SSH_AUTH_SOCK=/agent.sock"}, bdVars...)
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
		got := containerArgs(s, "/srv/t", tc.sh, "word-bd-1", tc.stdin, 7, []string{"--json", "list"})
		if !slices.Equal(got, tc.want) {
			t.Errorf("shape %d, stdin %t:\n got %q\nwant %q", tc.sh, tc.stdin, got, tc.want)
		}
	}
}

func hasPair(args []string, first, second string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == first && args[i+1] == second {
			return true
		}
	}
	return false
}

func TestContainerArgsCredsMount(t *testing.T) {
	s := settings{container: true, image: testImage, name: "word", actor: "Ada the agent", auth: "creds", creds: testCredsPath}
	got := containerArgs(s, "/srv/t", syncing, "word-bd-1", false, 7, []string{"--json", "list"})
	if !hasPair(got, "-v", testCredsPath+":/tmp/.dolt:ro,z") {
		t.Errorf("no read-only creds mount: %q", got)
	}
	if slices.Contains(got, "SSH_AUTH_SOCK=/agent.sock") || slices.Contains(got, ": /agent.sock") {
		t.Errorf("a creds container has the agent's socket: %q", got)
	}
	for _, a := range got {
		if strings.Contains(a, "/agent.sock") {
			t.Errorf("a creds container has the agent's socket: %q", got)
		}
	}
	if slices.Contains(got, "--network") {
		t.Errorf("a syncing container has no network: %q", got)
	}
}

func TestContainerArgsEnvPassThrough(t *testing.T) {
	s := settings{
		container: true, image: testImage, name: "word", actor: "Ada the agent",
		auth: "env", env: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
	}
	got := containerArgs(s, "/srv/t", syncing, "word-bd-1", false, 7, []string{"--json", "list"})
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		if !hasPair(got, "-e", name) {
			t.Errorf("no -e %s: %q", name, got)
		}
	}
	for _, a := range got {
		if strings.Contains(a, "SSH_AUTH_SOCK") || strings.Contains(a, "/agent.sock") {
			t.Errorf("an env container has the agent's socket: %q", got)
		}
	}
	// The names go to podman only when they are named extra, never by the allowlist.
	t.Setenv("AWS_ACCESS_KEY_ID", "not-a-real-value")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "not-a-real-value")
	if got := podmanEnv(nil); slices.ContainsFunc(got, func(kv string) bool {
		return strings.HasPrefix(kv, "AWS_")
	}) {
		t.Errorf("podmanEnv(nil) leaks AWS_*: %v", got)
	}
	gotEnv := podmanEnv([]string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"})
	for _, want := range []string{"AWS_ACCESS_KEY_ID=not-a-real-value", "AWS_SECRET_ACCESS_KEY=not-a-real-value"} {
		if !slices.Contains(gotEnv, want) {
			t.Errorf("podmanEnv(extra) misses %s: %v", want, gotEnv)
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
		// 40 seconds for the commands of an entry that does not sync, and two more.
		want := containerArgs(s, scope, plain, c.Args[i], false, 42, []string{"--json", "list", "--all", "--limit", "0"})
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
	// What podman says about itself is never read as what bd says about an issue. The first command of each op reads.
	t.Run("podman fails", func(t *testing.T) {
		tell(t, dir, "fail-run", "125\nError: image not found")
		defer func() { _ = os.Remove(filepath.Join(dir, "fail-run")) }()
		for _, req := range every(scope, plainContainer()) {
			ans := Handle(req)
			if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable ||
				ans.Error.Message != "podman failed: Error: image not found" {
				t.Errorf("%s: got %+v", req.Op, ans.Error)
			}
			calls := podmanCalls(t, dir)
			forget(t, dir)
			removedLast(t, calls)
		}
	})
}

// removedLast wants one container started, and as the last call its removal by name. It returns the name.
func removedLast(t *testing.T, calls []podmanCall) string {
	t.Helper()
	started := runs(calls)
	if len(started) == 0 {
		t.Fatalf("no container: %q", calls)
	}
	args := started[len(started)-1].Args
	name := args[slices.Index(args, "--name")+1]
	last := calls[len(calls)-1].Args
	if !slices.Equal(last, []string{"rm", "-f", "-t", "0", name}) {
		t.Errorf("last call %q, want the removal of %s", last, name)
	}
	return name
}

// The client can fail after the container has started, and the container then goes on. It is removed, and what is said
// of a command that writes is that the change may have been made.
func TestAContainerThatMayStillRunIsRemoved(t *testing.T) {
	dir, vanishing := fakeEngine(t), fakeEngine(t)
	t.Setenv("PATH", dir)

	for how, said := range map[string]string{
		"exit 125\nError: the connection was lost": "Error: the connection was lost",
		"exit 126\nError: boom":                    "Error: boom",
		"exit 137\n":                               "exit status 137",
		"kill":                                     "signal: killed",
		"hold":                                     "exec: WaitDelay expired before I/O complete",
		"flood":                                    "bd answered more than 64 MiB",
	} {
		name, _, _ := strings.Cut(how, "\n")
		t.Run(name, func(t *testing.T) {
			for word, req := range map[string]gungnir.TrackerRequest{
				"show":     {Op: gungnir.TrackerOpGet, Key: "bd-1"},
				"list":     {Op: gungnir.TrackerOpList, States: []string{"open"}},
				"create":   {Op: gungnir.TrackerOpAdd, ID: "x", Title: "t", State: "open"},
				"update":   {Op: gungnir.TrackerOpUpdate, Key: "bd-1", State: "closed"},
				"delete":   {Op: gungnir.TrackerOpDelete, Key: "bd-1"},
				"add":      {Op: gungnir.TrackerOpUpdate, Key: "bd-1", Comment: "c", ID: "c1"},
				"comments": {Op: gungnir.TrackerOpUpdate, Key: "bd-1", Comment: "c", ID: "c1"},
			} {
				_, _, scope := places(t)
				seedDB(t, scope, fakeDB{Next: 2, Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}}})
				forget(t, dir)
				tell(t, dir, "after-run", how)
				tell(t, dir, "on", word)
				req.Version, req.Target = 2, &gungnir.TrackerTarget{Scope: scope, Settings: plainContainer()}
				ans := Handle(req)
				want := "podman failed: " + said
				if word == "create" || word == "update" || word == "delete" || word == "add" {
					want += "; a change may have been made"
				}
				if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable || ans.Error.Message != want {
					t.Errorf("%s: got %+v, want %q", word, ans.Error, want)
				}
				calls := podmanCalls(t, dir)
				removedLast(t, calls)
				last := runs(calls)[len(runs(calls))-1].Args
				if !slices.Contains(last, word) {
					t.Errorf("%s: a command ran after the one that failed: %q", word, last)
				}
			}
		})
	}

	// When podman cannot be started, no container started and nothing was changed.
	t.Run("no container started", func(t *testing.T) {
		t.Setenv("PATH", vanishing)
		_, _, scope := places(t)
		tell(t, vanishing, "vanish", "")
		ans := Handle(every(scope, plainContainer())[2])
		if ans.Error == nil || !strings.HasPrefix(ans.Error.Message, "podman did not run: ") ||
			strings.Contains(ans.Error.Message, "may have been made") {
			t.Errorf("got %+v", ans.Error)
		}
	})
}

func TestALateContainerIsRemoved(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.alone, limits.remove = 500*time.Millisecond, 500*time.Millisecond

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
		return removedLast(t, calls)
	}

	for _, req := range every(scope, plainContainer()) {
		start := time.Now()
		ans := Handle(req)
		if d := time.Since(start); d > 8*time.Second {
			t.Errorf("%s: took %s", req.Op, d)
		}
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorUnreachable ||
			ans.Error.Message != "bd did not answer in time" {
			t.Errorf("%s: got %+v", req.Op, ans.Error)
		}
		removed(t)
	}

	t.Run("a write", func(t *testing.T) {
		tell(t, dir, "on", "delete")
		defer func() { _ = os.Remove(filepath.Join(dir, "on")) }()
		seedDB(t, scope, fakeDB{Next: 2, Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}}})
		ans := Handle(every(scope, plainContainer())[4])
		if ans.Error == nil || ans.Error.Message != "bd did not answer in time; a change may have been made" {
			t.Errorf("got %+v", ans.Error)
		}
		removedLast(t, podmanCalls(t, dir))
		forget(t, dir)
	})

	t.Run("a removal that hangs", func(t *testing.T) {
		tell(t, dir, "wait-rm", "20s")
		start := time.Now()
		ans := Handle(every(scope, plainContainer())[1])
		if d := time.Since(start); d > 8*time.Second {
			t.Errorf("took %s", d)
		}
		name := removed(t)
		want := "bd did not answer in time; the container " + name + " could not be removed"
		if ans.Error == nil || ans.Error.Message != want {
			t.Errorf("got %+v, want %q", ans.Error, want)
		}
	})
}

// The commands of one request share the time for the work.
func TestTheWorkShareIsOneForAllCommands(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.alone = 1500 * time.Millisecond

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

// The shipped limits of a request in containers leave ygg, which ends an adapter at 60 seconds, its margin.
func TestTheLimitsFit(t *testing.T) {
	s := time.Second
	got := []time.Duration{
		limits.lock, limits.checks, limits.pull, limits.work, limits.push, limits.remove, limits.beforeWork,
		limits.beforeWrite, limits.alone,
	}
	if want := []time.Duration{13 * s, 3 * s, 9 * s, 8 * s, 19 * s, 3 * s, 27 * s, 3 * s, 40 * s}; !slices.Equal(got, want) {
		t.Errorf("limits %v, want %v", got, want)
	}
	for _, sum := range []time.Duration{
		limits.lock + limits.checks + limits.pull + limits.work + limits.push + limits.remove,
		limits.checks + limits.alone + limits.remove,
	} {
		if sum > 55*s {
			t.Errorf("the shares make %s", sum)
		}
	}
}

// A request of version 1 has no settings, whatever it carries, and describe is of version 1 however it is asked.
func TestTheVersionsAsTheyAre(t *testing.T) {
	engine, bd := fakeEngine(t), fakeBD(t)
	t.Setenv("PATH", bd+string(os.PathListSeparator)+engine)
	_, _, scope := places(t)
	ans := Handle(gungnir.TrackerRequest{
		Version: 1, Op: gungnir.TrackerOpList, States: []string{"open"},
		Target: &gungnir.TrackerTarget{Scope: scope, Settings: plainContainer()},
	})
	if ans.Error != nil || ans.Version != 1 || len(podmanCalls(t, engine)) != 0 || len(readCalls(t, scope)) != 1 {
		t.Errorf("%+v, version %d, podman %q", ans.Error, ans.Version, podmanCalls(t, engine))
	}
	got := Handle(gungnir.TrackerRequest{Version: 2, Op: gungnir.TrackerOpDescribe})
	if got.Error != nil || got.Version != 1 || !slices.Equal(got.Versions, []int{1, 2}) {
		t.Errorf("describe: %+v", got)
	}
}

// With run: host, bd runs in the folder that was judged, not by the path that may have changed since.
func TestHostBDRunsInTheJudgedFolder(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	root, _, scope := places(t)
	link(t, scope, root+"/link")
	ans := Handle(gungnir.TrackerRequest{
		Version: 2, Op: gungnir.TrackerOpList, States: []string{"open"},
		Target: &gungnir.TrackerTarget{Scope: root + "/link", Settings: map[string]string{"run": "host"}},
	})
	calls := readCalls(t, scope)
	if ans.Error != nil || len(calls) != 1 || calls[0].BeadsDir != filepath.Join(scope, ".beads") || calls[0].Dir != scope {
		t.Errorf("%+v, calls %+v", ans.Error, calls)
	}
}

// What a request had already changed when it failed is said, so that a person does not do it a second time unawares.
func TestALaterFailureSaysThatAChangeWasMade(t *testing.T) {
	dir, bd := fakeEngine(t), fakeBD(t)
	t.Setenv("PATH", dir)
	const made, look = "; a change was made", "; a change was made; look with list before you try again"
	add := gungnir.TrackerRequest{Op: gungnir.TrackerOpAdd, ID: "x", Title: "t", State: "in_progress"}
	move := gungnir.TrackerRequest{Op: gungnir.TrackerOpUpdate, Key: "bd-1", State: "closed", Comment: "c", ID: "c1"}
	for name, tc := range map[string]struct {
		req      gungnir.TrackerRequest
		on, how  string
		kind     gungnir.TrackerErrorKind
		message  string
		statuses []string // of the items afterwards
	}{
		"add, the show fails": {
			add, "show", "exit 1\nError: boom", gungnir.TrackerErrorUnreachable, "Error: boom" + look,
			[]string{"open", "in_progress"},
		},
		"add, the show's answer cannot be read": {
			add, "show", "garble", gungnir.TrackerErrorUnreachable, unreadableAdd + look, []string{"open", "in_progress"},
		},
		"add, the create's answer cannot be read": {
			add, "create", "garble", gungnir.TrackerErrorUnreachable, unreadableAdd + look, []string{"open", "open"},
		},
		"add, a later write fails": {
			add, "update", "exit 137\nError: boom", gungnir.TrackerErrorUnreachable, "podman failed: Error: boom" + look,
			[]string{"open", "in_progress"},
		},
		"update, the comments fail": {
			move, "comments", "exit 125\nError: boom", gungnir.TrackerErrorUnreachable, "podman failed: Error: boom" + made,
			[]string{"closed"},
		},
		"update, the comments' answer cannot be read": {
			move, "comments", "garble", gungnir.TrackerErrorUnreachable,
			"bd comments answered output this adapter cannot read" + made, []string{"closed"},
		},
		"an add that undid its item": {
			gungnir.TrackerRequest{Op: gungnir.TrackerOpAdd, ID: "x", Title: "t", State: "nosuch"}, "-", "",
			gungnir.TrackerErrorUnknownState, "bd has no status nosuch", []string{"open"},
		},
		"an add that could not undo its item": {
			gungnir.TrackerRequest{Op: gungnir.TrackerOpAdd, ID: "x", Title: "t", State: "nosuch"}, "delete",
			"exit 1\nError: boom", gungnir.TrackerErrorUnreachable, "Error: boom" + look, []string{"open"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, scope := places(t)
			seedDB(t, scope, fakeDB{Next: 2, Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}}})
			_ = os.Remove(filepath.Join(dir, "after-run"))
			if tc.how != "" {
				tell(t, dir, "after-run", tc.how)
			}
			tell(t, dir, "on", tc.on)
			req := tc.req
			req.Version, req.Target = 2, &gungnir.TrackerTarget{Scope: scope, Settings: plainContainer()}
			ans := Handle(req)
			if ans.Error == nil || ans.Error.Kind != tc.kind || ans.Error.Message != tc.message {
				t.Errorf("got %+v, want %s %q", ans.Error, tc.kind, tc.message)
			}
			var statuses []string
			for _, is := range readDB(t, scope).Issues {
				statuses = append(statuses, is.Status)
			}
			if !slices.Equal(statuses, tc.statuses) {
				t.Errorf("statuses %v, want %v", statuses, tc.statuses)
			}
		})
	}

	// On the host, as before (R10): nothing is added to what bd says.
	t.Run("on the host", func(t *testing.T) {
		_, _, scope := places(t)
		seedDB(t, scope, fakeDB{Next: 2, RefuseComments: true, Issues: []fakeIssue{{ID: "bd-1", Title: "one", Status: "open"}}})
		t.Setenv("PATH", bd)
		req := move
		req.Version, req.Target = 1, &gungnir.TrackerTarget{Scope: scope}
		ans := Handle(req)
		if ans.Error == nil || strings.Contains(ans.Error.Message, "change") {
			t.Errorf("got %+v", ans.Error)
		}
	})
}

// A container ends by itself when the adapter was killed and cannot remove it.
func TestEveryContainerHasATimeLimit(t *testing.T) {
	w := newSyncWorld(t)
	if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil {
		t.Fatalf("%+v", ans.Error)
	}
	// Two seconds above the share: of the checks, the pull, the work and the push.
	want := map[string]int{"dolt remote list": 5, "dolt pull": 11, "show": 10, "update": 10, "dolt push": 21}
	seen := 0
	for _, c := range runs(podmanCalls(t, w.dir)) {
		bd := strings.Join(c.Args[slices.Index(c.Args, testImage)+1:], " ")
		for word, most := range want {
			if !strings.Contains(bd, word) {
				continue
			}
			seen++
			i := slices.Index(c.Args, "--timeout")
			if i < 0 {
				t.Errorf("%s: no --timeout: %q", bd, c.Args)
				continue
			}
			if n, err := strconv.Atoi(c.Args[i+1]); err != nil || n > most || n < most-2 {
				t.Errorf("%s: --timeout %s, want %d or a little less", bd, c.Args[i+1], most)
			}
		}
	}
	if seen != len(want) {
		t.Errorf("saw %d of %d containers", seen, len(want))
	}
}

func TestOnlyASyncHasANetwork(t *testing.T) {
	w := newSyncWorld(t)
	title := "new"
	for _, req := range []gungnir.TrackerRequest{
		{Op: gungnir.TrackerOpGet, Key: "bd-1"},
		{Op: gungnir.TrackerOpList},
		addTwo(),
		{Op: gungnir.TrackerOpUpdate, Key: "bd-1", Title: title, State: "closed", Comment: "c", ID: "c1"},
		{Op: gungnir.TrackerOpDelete, Key: "bd-1"},
	} {
		// The mark makes a read sync too.
		tell(t, w.stateDir(t), "not-sent", "")
		forget(t, w.dir)
		if ans := w.ask(t, req); ans.Error != nil {
			t.Fatalf("%s: %+v", req.Op, ans.Error)
		}
		synced := map[string]int{}
		for _, c := range runs(podmanCalls(t, w.dir)) {
			bd := strings.Join(c.Args[slices.Index(c.Args, testImage)+1:], " ")
			sync := bd == "dolt pull" || bd == "dolt push"
			sock := slices.Contains(c.Args, "SSH_AUTH_SOCK=/agent.sock") || slices.Contains(c.Args, w.in["socket"]+":/agent.sock")
			offline := slices.Contains(c.Args, "--network")
			if sync {
				synced[bd]++
			}
			if sock != sync || offline == sync {
				t.Errorf("%s: %q has socket %v, no network %v", req.Op, bd, sock, offline)
			}
		}
		if synced["dolt pull"] != 1 || synced["dolt push"] != 1 {
			t.Errorf("%s: synced %v", req.Op, synced)
		}
	}
	forget(t, w.dir)
	ans := Handle(gungnir.TrackerRequest{Version: 1, Op: gungnir.TrackerOpDescribe})
	if ans.Error != nil || len(podmanCalls(t, w.dir)) != 0 {
		t.Errorf("describe: %+v, calls %v", ans.Error, podmanCalls(t, w.dir))
	}
}
