// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ouroboric-dev/gungnir"
)

const (
	testImage       = "localhost/beads:1"
	testRemote      = "git+ssh://git@example.org/org/tracker.git"
	testSocket      = "/run/agent/tracker.sock"
	testFingerprint = "SHA256:0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	testCredsRemote = "https://doltremoteapi.dolthub.com/org/tracker"
	testCredsPath   = "/srv/.dolt"
)

// with returns base with the pairs set; a pair with the value "-" is taken out.
func with(base map[string]string, pairs ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] == "-" {
			delete(out, pairs[i])
			continue
		}
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

func plainContainer() map[string]string {
	return map[string]string{"run": "container", "sync": "no", "image": testImage}
}

func syncingContainer() map[string]string {
	return map[string]string{
		"run": "container", "image": testImage, "remote": testRemote, "socket": testSocket,
		"fingerprint": testFingerprint,
	}
}

// places makes a home folder and a scope folder with a database, each outside the other, and sets HOME.
func places(t *testing.T) (root, home, scope string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, scope = filepath.Join(root, "home"), filepath.Join(root, "tracker")
	mkdir(t, home)
	seedDB(t, scope, fakeDB{Next: 1})
	t.Setenv("HOME", home)
	return root, home, scope
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// refused asks the adapter, with both programs there, to list and to add, and wants invalid with msg and no program run.
func refused(t *testing.T, dir, scope string, in map[string]string, msg string) {
	t.Helper()
	for _, op := range []gungnir.TrackerOp{gungnir.TrackerOpList, gungnir.TrackerOpAdd} {
		ans := Handle(gungnir.TrackerRequest{
			Version: 2, Op: op, ID: "x", Title: "t",
			Target: &gungnir.TrackerTarget{Scope: scope, Settings: in},
		})
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid || ans.Error.Message != msg {
			t.Errorf("%s: got %+v, want invalid %q", op, ans.Error, msg)
		}
		if ans.Version != 2 {
			t.Errorf("%s: answer version %d", op, ans.Version)
		}
	}
	if calls := podmanCalls(t, dir); len(calls) != 0 {
		t.Errorf("podman ran: %v", calls)
	}
	if calls := readCallsIfAny(t, scope); len(calls) != 0 {
		t.Errorf("bd ran: %v", calls)
	}
}

func TestSettings(t *testing.T) {
	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	_, _, scope := places(t)

	five := 5 * time.Minute
	hostSync := map[string]string{"sync": "yes"}
	for name, tc := range map[string]struct {
		in   map[string]string
		want settings
	}{
		"none":            {map[string]string{}, settings{}},
		"host":            {map[string]string{"run": "host"}, settings{}},
		"not sync":        {map[string]string{"sync": "no"}, settings{}},
		"host that syncs": {hostSync, settings{sync: true, pullAfter: five, auth: "ssh-agent"}},
		"host that syncs with all": {
			with(hostSync, "remote", testRemote, "socket", testSocket, "pull_after", "0s"),
			settings{sync: true, remote: testRemote, socket: testSocket, auth: "ssh-agent"},
		},
		"container": {plainContainer(), settings{container: true, image: testImage, name: "bifrost-beads", actor: "agent"}},
		"container named": {
			with(plainContainer(), "name", "0a.b_c-d", "actor", "Ada the agent"),
			settings{container: true, image: testImage, name: "0a.b_c-d", actor: "Ada the agent"},
		},
		"container that syncs": {syncingContainer(), settings{
			container: true, image: testImage, name: "bifrost-beads", actor: "agent", sync: true, pullAfter: five,
			remote: testRemote, socket: testSocket, fingerprint: testFingerprint, auth: "ssh-agent",
		}},
		"container that says yes": {with(syncingContainer(), "sync", "yes", "pull_after", "90s"), settings{
			container: true, image: testImage, name: "bifrost-beads", actor: "agent", sync: true,
			pullAfter: 90 * time.Second, remote: testRemote, socket: testSocket, fingerprint: testFingerprint, auth: "ssh-agent",
		}},
	} {
		got, err := parseSettings(scope, tc.in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got.dir = ""
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}

	const (
		notKnown  = "; the settings are run, image, name, actor, sync, remote, pull_after, socket, fingerprint, auth, creds and env"
		badName   = "the setting name takes lowercase letters, digits, ., _ and -, a letter or digit first"
		badImage  = "the setting image takes the name of an image, which does not start with -"
		badRemote = "the setting remote takes the address of the one remote, with :// and with no password, space, quote, \\ or # in it"
		badAge    = "the setting pull_after takes a Go duration of zero or more, such as 5m"
		badSocket = "the setting socket takes an absolute path with no : and no line break"
		badPrint  = "the setting fingerprint takes the fingerprint of the key, SHA256: first, as ssh-keygen -lf prints it"
		badActor  = "the setting actor takes a name on one line"
	)
	control := func(k string) string { return "the setting " + k + " takes a value with no control character" }
	noContainer := func(k string) string { return "the setting " + k + " takes a value only with run: container" }
	noSync := func(k string) string { return "the setting " + k + " takes a value only in an entry that syncs" }
	missing := func(k, takes string) string { return "the setting " + k + " is missing; it takes " + takes }
	syncing := syncingContainer()

	type refusal struct {
		in  map[string]string
		msg string
	}
	cases := map[string]refusal{
		"unknown":            {with(plainContainer(), "images", "x"), `the setting "images" is not known` + notKnown},
		"run":                {map[string]string{"run": "docker"}, "the setting run takes host or container"},
		"run empty":          {map[string]string{"run": ""}, "the setting run takes host or container"},
		"sync":               {map[string]string{"sync": "true"}, "the setting sync takes yes or no"},
		"no image":           {with(plainContainer(), "image", "-"), missing("image", "the image that holds bd")},
		"image empty":        {with(plainContainer(), "image", ""), badImage},
		"image as an option": {with(plainContainer(), "image", "--privileged"), badImage},
		"image on host":      {map[string]string{"image": testImage}, noContainer("image")},
		"name on host":       {map[string]string{"name": "x"}, noContainer("name")},
		"actor on host":      {map[string]string{"actor": "x"}, noContainer("actor")},
		"print on host":      {with(hostSync, "fingerprint", testFingerprint), noContainer("fingerprint")},
		"name empty":         {with(plainContainer(), "name", ""), badName},
		"name upper":         {with(plainContainer(), "name", "Beads"), badName},
		"name dash first":    {with(plainContainer(), "name", "-x"), badName},
		"name with space":    {with(plainContainer(), "name", "a b"), badName},
		"actor empty":        {with(plainContainer(), "actor", " "), badActor},
		"actor two lines":    {with(plainContainer(), "actor", "a\u2028b"), control("actor")},
		"remote no sync":     {with(plainContainer(), "remote", testRemote), noSync("remote")},
		"age no sync":        {with(plainContainer(), "pull_after", "1m"), noSync("pull_after")},
		"socket no sync":     {map[string]string{"socket": testSocket}, noSync("socket")},
		"print no sync":      {with(plainContainer(), "fingerprint", testFingerprint), noSync("fingerprint")},
		"no remote":          {with(syncing, "remote", "-"), missing("remote", "the address of the one remote")},
		"no socket":          {with(syncing, "socket", "-"), missing("socket", "the absolute path of the SSH agent's socket")},
		"no print": {
			with(syncing, "fingerprint", "-"),
			missing("fingerprint", "the fingerprint of the one key that the agent may hold"),
		},
		"sync is the default": {map[string]string{"run": "container", "image": testImage}, missing("remote", "the address of the one remote")},
		"remote empty":        {with(syncing, "remote", ""), badRemote},
		"password":            {with(syncing, "remote", "git+https://ada:hunter2@example.org/t.git"), badRemote},
		"password scp":        {with(syncing, "remote", "ada:hunter2@example.org:org/t.git"), badRemote},
		"password with slash": {with(syncing, "remote", "https://ada:hun/ter2@example.org/t.git"), badRemote},
		"password and break":  {with(syncing, "remote", "https://ada:hunter2@example.org/\nt"), control("remote")},
		// bd would read another value in config.yaml than the one that the same text there is judged as.
		"remote with a space":     {with(syncing, "remote", "https://example.org/t.git x"), badRemote},
		"remote with a no-break":  {with(syncing, "remote", "https://example.org/t.git\u00a0"), badRemote},
		"remote with a quote":     {with(syncing, "remote", `https://example.org/t".git`), badRemote},
		"remote with a tick":      {with(syncing, "remote", "https://example.org/t'.git"), badRemote},
		"remote with a backslash": {with(syncing, "remote", `https://example.org/t\x2e.git`), badRemote},
		"remote with a hash":      {with(syncing, "remote", "https://example.org/t.git#x"), badRemote},
		"remote with no scheme":   {with(syncing, "remote", "git@example.org:org/t.git"), badRemote},
		"age no number":           {with(syncing, "pull_after", "soon"), badAge},
		"age below zero":          {with(syncing, "pull_after", "-1s"), badAge},
		"age empty":               {with(syncing, "pull_after", ""), badAge},
		"socket relative":         {with(syncing, "socket", "run/agent.sock"), badSocket},
		"socket empty":            {with(syncing, "socket", ""), badSocket},
		"socket with colon":       {with(syncing, "socket", "/run/a:b"), badSocket},
		"print md5":               {with(syncing, "fingerprint", "MD5:aa:bb"), badPrint},
		"print short":             {with(syncing, "fingerprint", "SHA256:abc"), badPrint},
	}
	// A control character in any value is refused, whatever a caller checked before.
	for _, k := range []string{"run", "image", "name", "actor", "sync", "remote", "pull_after", "socket", "fingerprint", "auth", "creds", "env"} {
		for _, c := range []string{"\x00", "\n", "\x1b", "\x7f", "\u0085", "\u009f", "\u2028", "\u2029"} {
			cases[fmt.Sprintf("control %s %q", k, c)] = refusal{with(syncing, k, "a"+c+"b"), control(k)}
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			refused(t, dir, scope, tc.in, tc.msg)
			_, err := parseSettings(scope, tc.in)
			if err == nil {
				t.Fatal("parseSettings took them")
			}
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "ter2") {
				t.Errorf("the refusal prints the password: %v", err)
			}
		})
	}
}

func TestPlaces(t *testing.T) {
	dir := fakeEngine(t)
	t.Setenv("PATH", dir)
	const (
		badScope = "target.scope takes an absolute path with no : and no line break"
		badSock  = "the setting socket takes an absolute path with no : and no line break"
		inside   = "the setting socket lies inside the scope folder, which every container has"
		noHome   = "HOME is not set or is not an absolute path, so the places cannot be judged"
	)
	high := func(s string) string {
		return s + ": the scope folder may not be /, the home folder or a folder above it"
	}
	state := func(s string) string {
		return s + ": the scope folder may not hold the state folder ~/.local/state/bifrost/beads"
	}
	repo := func(s, repository string) string {
		return s + ": a tracker that syncs may only be in a folder outside every repository, and " + repository +
			" holds a .git: choose another data folder"
	}

	t.Run("relative scope", func(t *testing.T) {
		places(t)
		refused(t, dir, "tracker", plainContainer(), badScope)
	})
	t.Run("scope with a colon", func(t *testing.T) {
		root, _, _ := places(t)
		refused(t, dir, root+"/a:b", plainContainer(), badScope)
		refused(t, dir, root+"/a\nb", plainContainer(), badScope)
		mkdir(t, root+"/c:d")
		link(t, root+"/c:d", root+"/plain")
		refused(t, dir, root+"/plain", plainContainer(), badScope)
	})
	t.Run("socket whose link leads to a colon", func(t *testing.T) {
		root, _, scope := places(t)
		mkdir(t, root+"/c:d")
		link(t, root+"/c:d", root+"/plain")
		refused(t, dir, scope, with(syncingContainer(), "socket", root+"/plain/agent.sock"), badSock)
	})
	t.Run("socket inside the scope folder", func(t *testing.T) {
		root, _, scope := places(t)
		link(t, scope, root+"/link")
		for _, socket := range []string{scope + "/agent.sock", scope, root + "/link/agent.sock", root + "/link/no/such/agent.sock"} {
			refused(t, dir, scope, with(syncingContainer(), "socket", socket), inside)
		}
		// The scope folder itself may be named through a link.
		refused(t, dir, root+"/link", with(syncingContainer(), "socket", scope+"/agent.sock"), inside)
		// A link that lies in the scope folder is one that a container can point anywhere.
		link(t, root+"/outside.sock", scope+"/agent.sock")
		refused(t, dir, scope, with(syncingContainer(), "socket", scope+"/agent.sock"), inside)
		link(t, scope+"/agent.sock", root+"/round.sock")
		refused(t, dir, scope, with(syncingContainer(), "socket", root+"/round.sock"), inside)
	})
	t.Run("the root, the home folder and above", func(t *testing.T) {
		root, home, _ := places(t)
		link(t, "/", root+"/slash")
		link(t, home, root+"/homelink")
		link(t, root, home+"/above")
		for _, scope := range []string{"/", root + "/slash", home, root + "/homelink", root, home + "/above", home + "/.."} {
			refused(t, dir, scope, plainContainer(), high(scope))
			refused(t, dir, scope, map[string]string{"run": "host"}, high(scope))
		}
	})
	t.Run("a home folder that is a link", func(t *testing.T) {
		root, home, _ := places(t)
		link(t, home, root+"/homelink")
		t.Setenv("HOME", root+"/homelink")
		refused(t, dir, home, plainContainer(), high(home))
	})
	t.Run("no home folder", func(t *testing.T) {
		_, _, scope := places(t)
		for _, home := range []string{"", "home"} {
			t.Setenv("HOME", home)
			refused(t, dir, scope, plainContainer(), noHome)
		}
	})
	t.Run("the state folder", func(t *testing.T) {
		root, home, _ := places(t)
		for _, scope := range []string{home + "/.local", home + "/.local/state", home + "/.local/state/bifrost/beads"} {
			refused(t, dir, scope, plainContainer(), state(scope))
		}
		// The state folder through a link: whatever holds it where it lands.
		mkdir(t, root+"/elsewhere/state")
		mkdir(t, home+"/.local")
		link(t, root+"/elsewhere/state", home+"/.local/state")
		link(t, root+"/elsewhere", root+"/way")
		for _, scope := range []string{root + "/elsewhere", root + "/elsewhere/state", root + "/way"} {
			refused(t, dir, scope, plainContainer(), state(scope))
		}
	})

	// The way to the state folder goes through a link that a container of the scope folder could point anywhere.
	t.Run("a link to the state folder in the scope folder", func(t *testing.T) {
		root, home, scope := places(t)
		mkdir(t, root+"/elsewhere")
		mkdir(t, home+"/.local")
		link(t, root+"/elsewhere", scope+"/st")
		link(t, scope+"/st", home+"/.local/state")
		refused(t, dir, scope, plainContainer(), state(scope))
		refused(t, dir, scope, map[string]string{"run": "host"}, state(scope))
	})
	t.Run("the engine's socket", func(t *testing.T) {
		root, _, scope := places(t)
		engine := func(s string) string { return s + ": the scope folder may not hold the engine's socket" }
		link(t, scope, root+"/link")
		link(t, root+"/outside.sock", scope+"/chosen.sock")
		for _, host := range []string{
			"unix://" + scope + "/podman.sock", "unix:" + scope + "/podman.sock", scope + "/podman.sock",
			"unix://" + root + "/link/podman.sock", "unix://" + scope + "/chosen.sock",
		} {
			t.Setenv("CONTAINER_HOST", host)
			refused(t, dir, scope, plainContainer(), engine(scope))
		}
		// An entry that runs bd on the host has no engine, and a socket elsewhere is nothing to it.
		for host, in := range map[string]map[string]string{
			"unix://" + scope + "/podman.sock":  {"run": "host"},
			"unix://" + scope + "2/podman.sock": plainContainer(),
			"ssh://core@example.org/run/p.sock": plainContainer(),
		} {
			t.Setenv("CONTAINER_HOST", host)
			if _, err := parseSettings(scope, in); err != nil {
				t.Errorf("%s: %v", host, err)
			}
		}
	})
	t.Run("the agent of the environment", func(t *testing.T) {
		root, _, scope := places(t)
		link(t, scope, root+"/link")
		link(t, root+"/outside.sock", scope+"/chosen.sock")
		msg := scope + ": the scope folder may not hold the SSH agent's socket that SSH_AUTH_SOCK names"
		for _, socket := range []string{scope + "/agent.sock", root + "/link/agent.sock", scope + "/chosen.sock"} {
			t.Setenv("SSH_AUTH_SOCK", socket)
			refused(t, dir, scope, plainContainer(), msg)
		}
		for socket, in := range map[string]map[string]string{
			scope + "/agent.sock":  {"run": "host"},
			scope + "2/agent.sock": plainContainer(),
			"":                     plainContainer(),
		} {
			t.Setenv("SSH_AUTH_SOCK", socket)
			if _, err := parseSettings(scope, in); err != nil {
				t.Errorf("%q: %v", socket, err)
			}
		}
	})
	t.Run("a neighbour of the scope folder", func(t *testing.T) {
		_, _, scope := places(t)
		if _, err := parseSettings(scope, with(syncingContainer(), "socket", scope+"2/agent.sock")); err != nil {
			t.Error(err)
		}
		if within("/srv/tracker2", "/srv/tracker") || !within("/srv/tracker/x", "/srv/tracker") || !within("/x", "/") {
			t.Error("within")
		}
	})
	// A path that cannot be walked, or of which it cannot be told whether it is in a repository, is refused.
	t.Run("a path that cannot be told", func(t *testing.T) {
		root, _, scope := places(t)
		tell(t, root, "file", "")
		t.Setenv("CONTAINER_HOST", "unix://"+root+"/file/x")
		if _, err := parseSettings(scope, plainContainer()); err == nil ||
			!strings.HasPrefix(err.Error(), "the engine's socket's path cannot be resolved: ") {
			t.Errorf("engine: %v", err)
		}
		t.Setenv("CONTAINER_HOST", "")
		for name, tc := range map[string]struct {
			scope  string
			in     map[string]string
			starts string
		}{
			"scope":  {root + "/file/x", plainContainer(), root + "/file/x: the scope folder's path cannot be resolved: "},
			"socket": {scope, with(syncingContainer(), "socket", root+"/file/x"), "the socket's path cannot be resolved: "},
			"git":    {root + "/file", syncingContainer(), root + "/file: whether the folder lies in a repository cannot be told: "},
		} {
			_, err := parseSettings(tc.scope, tc.in)
			if err == nil || !strings.HasPrefix(err.Error(), tc.starts) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})

	// A container of a scope folder inside the state folder could write another tracker's marks.
	t.Run("inside the state folder", func(t *testing.T) {
		root, home, _ := places(t)
		state := home + "/.local/state/bifrost/beads"
		mkdir(t, state+"/0123/deeper")
		link(t, state+"/0123", root+"/into")
		in := func(s string) string {
			return s + ": the scope folder may not lie inside the state folder ~/.local/state/bifrost/beads"
		}
		for _, scope := range []string{state + "/0123", state + "/0123/deeper", state + "/not-there", root + "/into"} {
			refused(t, dir, scope, plainContainer(), in(scope))
			refused(t, dir, scope, map[string]string{"run": "host"}, in(scope))
		}
	})
	t.Run("inside a state folder that is a link", func(t *testing.T) {
		root, home, _ := places(t)
		mkdir(t, root+"/elsewhere/bifrost/beads/0123")
		mkdir(t, home+"/.local")
		link(t, root+"/elsewhere", home+"/.local/state")
		scope := root + "/elsewhere/bifrost/beads/0123"
		refused(t, dir, scope, plainContainer(), scope+": the scope folder may not lie inside the state folder ~/.local/state/bifrost/beads")
	})

	// Only an entry that syncs has to lie outside every repository.
	// repositories makes scope folders that lie in a repository, and says which folder that is for each.
	repositories := func(t *testing.T) (root string, scopes map[string]string) {
		root, _, _ = places(t)
		mkdir(t, root+"/repo/.git")
		mkdir(t, root+"/repo/a/b")
		mkdir(t, root+"/tree/sub")
		if err := os.WriteFile(root+"/tree/.git", []byte("gitdir: elsewhere\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mkdir(t, root+"/own/.git")
		mkdir(t, root+"/free")
		link(t, root+"/repo/a", root+"/into")
		link(t, root+"/free", root+"/repo/out") // a link that a committed file chose
		link(t, root+"/repo/out", root+"/round")
		repo, tree := root+"/repo", root+"/tree"
		return root, map[string]string{
			repo: repo, repo + "/a/b": repo, tree: tree, tree + "/sub": tree, root + "/own": root + "/own",
			root + "/into": repo, root + "/into/b": repo, repo + "/out": repo, root + "/round": repo,
		}
	}
	t.Run("a repository", func(t *testing.T) {
		_, scopes := repositories(t)
		for scope, repository := range scopes {
			for _, in := range []map[string]string{syncingContainer(), {"sync": "yes"}} {
				refused(t, dir, scope, in, repo(scope, repository))
			}
		}
	})
	t.Run("a repository and no sync", func(t *testing.T) {
		_, scopes := repositories(t)
		for scope := range scopes {
			for _, in := range []map[string]string{plainContainer(), {"run": "host"}} {
				if _, err := parseSettings(scope, in); err != nil {
					t.Errorf("%s: %v", scope, err)
				}
			}
		}
	})
	t.Run("the resolved paths are what is used", func(t *testing.T) {
		root, _, scope := places(t)
		link(t, scope, root+"/link")
		mkdir(t, root+"/sockets")
		link(t, root+"/sockets", root+"/socketlink")
		s, err := parseSettings(root+"/link", with(syncingContainer(), "socket", root+"/socketlink/agent.sock"))
		if err != nil {
			t.Fatal(err)
		}
		if s.dir != scope || s.socket != root+"/sockets/agent.sock" {
			t.Errorf("dir %q, socket %q", s.dir, s.socket)
		}
	})
}

// credsContainer is a container entry that syncs over HTTPS, with the credentials in a folder.
func credsContainer(creds string) map[string]string {
	return map[string]string{
		"run": "container", "image": testImage, "remote": testCredsRemote, "auth": "creds", "creds": creds,
	}
}

// envContainer is a container entry that syncs over HTTPS, with the credentials in variables.
func envContainer(env string) map[string]string {
	return map[string]string{
		"run": "container", "image": testImage, "remote": testCredsRemote, "auth": "env", "env": env,
	}
}

func TestParseSettingsLegacySSH(t *testing.T) {
	_, _, scope := places(t)
	// No auth at all: the entry behaves as it always has.
	s, err := parseSettings(scope, syncingContainer())
	if err != nil {
		t.Fatal(err)
	}
	if s.auth != "ssh-agent" || s.socket != testSocket || s.fingerprint != testFingerprint {
		t.Errorf("got %+v", s)
	}
	// Saying the same out loud changes nothing.
	s, err = parseSettings(scope, with(syncingContainer(), "auth", "ssh-agent"))
	if err != nil {
		t.Fatal(err)
	}
	if s.auth != "ssh-agent" || s.socket != testSocket {
		t.Errorf("got %+v", s)
	}
}

func TestParseSettingsCreds(t *testing.T) {
	_, _, scope := places(t)
	s, err := parseSettings(scope, credsContainer(testCredsPath))
	if err != nil {
		t.Fatal(err)
	}
	if s.auth != "creds" || s.creds != testCredsPath || s.socket != "" || s.fingerprint != "" {
		t.Errorf("got %+v", s)
	}
	for name, in := range map[string]map[string]string{
		"socket with creds":      with(credsContainer(testCredsPath), "socket", testSocket),
		"fingerprint with creds": with(credsContainer(testCredsPath), "fingerprint", testFingerprint),
		"creds missing":          with(credsContainer(testCredsPath), "creds", "-"),
		"creds relative":         credsContainer("srv/.dolt"),
		"creds empty":            credsContainer(""),
		"creds with colon":       credsContainer("/srv/a:b"),
		"creds with a bad auth":  with(credsContainer(testCredsPath), "auth", "ssh"),
	} {
		if _, err := parseSettings(scope, in); err == nil {
			t.Errorf("%s: parseSettings took them", name)
		}
	}
}

func TestParseSettingsEnvRefusesValues(t *testing.T) {
	_, _, scope := places(t)
	for _, env := range []string{
		"AWS_ACCESS_KEY_ID=secret",
		"AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY=secret",
		"lowercase",
		"AWS-KEY",
		"AWS_ACCESS_KEY_ID,",
		",AWS_ACCESS_KEY_ID",
		"",
		"AWS_ACCESS_KEY_ID,AWS_ACCESS_KEY_ID",
	} {
		_, err := parseSettings(scope, envContainer(env))
		if err == nil {
			t.Errorf("env %q: parseSettings took it", env)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("env %q: the refusal prints the value: %v", env, err)
		}
	}
	if _, err := parseSettings(scope, with(envContainer("AWS_ACCESS_KEY_ID"), "env", "-")); err == nil {
		t.Error("env missing with auth: env and run: container: parseSettings took it")
	}
	// env names take a value only with auth: env.
	if _, err := parseSettings(scope, with(syncingContainer(), "env", "AWS_ACCESS_KEY_ID")); err == nil {
		t.Error("env with auth: ssh-agent: parseSettings took it")
	}
	if _, err := parseSettings(scope, with(plainContainer(), "env", "AWS_ACCESS_KEY_ID")); err == nil {
		t.Error("env in an entry that does not sync: parseSettings took it")
	}
}

func TestParseSettingsEnvNames(t *testing.T) {
	_, _, scope := places(t)
	s, err := parseSettings(scope, envContainer("AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	if s.auth != "env" {
		t.Errorf("auth %q", s.auth)
	}
	if got := s.envNames(); !slices.Equal(got, []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}) {
		t.Errorf("envNames() %v", got)
	}
	// A single name, and a name with a digit and an underscore first.
	s, err = parseSettings(scope, envContainer("_TOKEN_1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.envNames(); !slices.Equal(got, []string{"_TOKEN_1"}) {
		t.Errorf("envNames() %v", got)
	}
}

func TestParseSettingsNoneHostOnly(t *testing.T) {
	_, _, scope := places(t)
	if _, err := parseSettings(scope, with(map[string]string{
		"run": "container", "image": testImage, "remote": testCredsRemote, "auth": "none",
	}, "sync", "yes")); err == nil {
		t.Error("auth: none with run: container: parseSettings took it")
	}
	if _, err := parseSettings(scope, with(map[string]string{
		"run": "container", "image": testImage, "remote": testCredsRemote, "auth": "none", "socket": testSocket,
	}, "sync", "yes")); err == nil {
		t.Error("auth: none with a socket: parseSettings took it")
	}
	s, err := parseSettings(scope, map[string]string{
		"run": "host", "sync": "yes", "remote": testCredsRemote, "auth": "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.auth != "none" || !s.sync || s.container {
		t.Errorf("got %+v", s)
	}
}

func TestJudgePlacesCredsInsideScope(t *testing.T) {
	root, _, scope := places(t)
	for _, creds := range []string{scope + "/.dolt", scope} {
		if _, err := parseSettings(scope, credsContainer(creds)); err == nil ||
			!strings.Contains(err.Error(), "the setting creds lies inside the scope folder") {
			t.Errorf("creds %s: got %v", creds, err)
		}
	}
	// A link in the scope folder is one that a container can point anywhere.
	link(t, scope, root+"/link")
	if _, err := parseSettings(scope, credsContainer(root+"/link/.dolt")); err == nil ||
		!strings.Contains(err.Error(), "the setting creds lies inside the scope folder") {
		t.Errorf("creds through a link: got %v", err)
	}
	// A neighbour is fine.
	if _, err := parseSettings(scope, credsContainer(scope+"2/.dolt")); err != nil {
		t.Errorf("neighbour: %v", err)
	}
}

// A relative SSH_AUTH_SOCK names a socket too.
func TestARelativeAgentSocketInTheScopeFolder(t *testing.T) {
	root, _, scope := places(t)
	t.Chdir(scope)
	t.Setenv("SSH_AUTH_SOCK", "agent.sock")
	_, err := parseSettings(scope, with(syncingContainer(), "socket", root+"/agent.sock"))
	if err == nil || !strings.Contains(err.Error(), "may not hold the SSH agent's socket") {
		t.Errorf("got %v", err)
	}
}
