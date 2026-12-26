// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

const (
	cacheDir = ".beads/embeddeddolt/beads/.dolt/git-remote-cache"
	repoDir  = cacheDir + "/cdfe/repo.git"
)

// gitConfig is the config that git writes in the cache of the remote testRemote.
const gitConfig = "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = true\n" +
	"[remote \"origin\"]\n\turl = ssh://git@example.org/org/tracker.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"

// cache makes the git cache of the database as git does.
func (w *syncWorld) cache(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(w.scope, cacheDir)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"/hooks", "/branches", "/info", "/objects/info", "/refs/heads", "/refs/remotes/origin"} {
		mkdir(t, filepath.Join(w.scope, repoDir+d))
	}
	for name, text := range map[string]string{
		"/config": gitConfig, "/HEAD": "ref: refs/heads/master\n", "/objects/info/packs": "",
		// A branch may have any name.
		"/refs/heads/config": "0000000000000000000000000000000000000000\n",
	} {
		tell(t, filepath.Join(w.scope, repoDir), name, text)
	}
}

func TestAGitCacheThatGitDidNotWrite(t *testing.T) {
	const list = "plain: --json dolt remote list"
	w := newSyncWorld(t)
	w.cache(t)
	if ans := w.ask(t, moveReq("", "open")); ans.Error != nil || ans.NotSent != "" {
		t.Fatalf("what git writes is refused: %+v, not sent %q", ans.Error, ans.NotSent)
	}

	repo := filepath.Join(w.scope, repoDir)
	add := func(line string) func(*testing.T) {
		return func(t *testing.T) { tell(t, repo, "config", gitConfig+line) }
	}
	file := func(name, text string) func(*testing.T) {
		return func(t *testing.T) {
			mkdir(t, filepath.Dir(filepath.Join(repo, name)))
			tell(t, repo, name, text)
		}
	}
	// moved puts the folder or file name elsewhere in the scope folder and leaves a link to it.
	moved := func(name string) func(*testing.T) {
		return func(t *testing.T) {
			from, to := filepath.Join(w.scope, name), filepath.Join(w.scope, "elsewhere")
			if err := os.RemoveAll(to); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
			link(t, to, from)
		}
	}
	const config = repoDir + "/config"
	for name, tc := range map[string]struct {
		plant func(*testing.T)
		where string
	}{
		"include":    {add("[include]\n\tpath = /data/x\n"), config},
		"sshCommand": {add("[core]\n\tsshCommand = /data/x\n"), config},
		"fsmonitor":  {add("[core]\n\tfsmonitor = /data/x\n"), config},
		"credential": {add("[credential]\n\thelper = !/data/x\n"), config},
		"proxy":      {add("\tproxy = /data/x\n"), config},
		"uploadpack": {add("\tuploadpack = /data/x\n"), config},
		"insteadOf":  {add("[url \"ssh://git@example.net/\"]\n\tinsteadOf = ssh://git@example.org/\n"), config},
		"another url": {func(t *testing.T) {
			tell(t, repo, "config", strings.Replace(gitConfig, "example.org", "example.net", 1))
		}, config},
		"another name":  {add("[remote \"x\"]\n\turl = ssh://git@example.org/org/tracker.git\n"), config},
		"a second url":  {add("\turl = ssh://git@example.net/t.git\n"), config},
		"a comment":     {add("# x\n"), config},
		"a long file":   {add(strings.Repeat("\tbare = true\n", 10000)), config},
		"worktree":      {file("config.worktree", ""), repoDir + "/config.worktree"},
		"commondir":     {file("commondir", "/data"), repoDir + "/commondir"},
		"alternates":    {file("objects/info/alternates", "/data"), repoDir + "/objects/info/alternates"},
		"http":          {file("objects/info/http-alternates", "x"), repoDir + "/objects/info/http-alternates"},
		"remotes":       {file("remotes/origin", "URL: x"), repoDir + "/remotes/origin"},
		"branches":      {file("branches/origin", "x"), repoDir + "/branches/origin"},
		"a second repo": {file("sub/config", "[core]\n\tfsmonitor = x\n"), repoDir + "/sub/config"},
		"a file for the repository": {func(t *testing.T) {
			if err := os.RemoveAll(repo); err != nil {
				t.Fatal(err)
			}
			tell(t, filepath.Dir(repo), "repo.git", "gitdir: /data/x\n")
		}, repoDir},
		"a config that is a link":     {moved(config), config},
		"a repository that is a link": {moved(repoDir), repoDir},
		"a cache that is a link":      {moved(cacheDir), cacheDir},
		"a pipe": {func(t *testing.T) {
			if err := os.Remove(filepath.Join(repo, "config")); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(filepath.Join(repo, "config"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, config},
	} {
		t.Run(name, func(t *testing.T) {
			w.cache(t)
			tc.plant(t)
			forget(t, w.dir)
			where := tc.where
			folder := where[:strings.Index(where+"/", "git-remote-cache/")+len("git-remote-cache")]
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
				"the git cache of the database is not as git writes it: "+where+"; a person can remove the folder "+folder+
					", and bd makes it again"+nothing)
			wantSteps(t, w.steps(t), list)
		})
	}

	// into moves the folder name below the refs of a second cache and leaves a link to it.
	into := func(t *testing.T, name string) (back func()) {
		t.Helper()
		const deep = "q/git-remote-cache/a/b/refs/x"
		if err := os.RemoveAll(filepath.Join(w.scope, "q")); err != nil {
			t.Fatal(err)
		}
		mkdir(t, filepath.Join(w.scope, deep))
		from, to := filepath.Join(w.scope, name), filepath.Join(w.scope, deep, filepath.Base(name))
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		link(t, to, from)
		return func() {
			if err := os.Remove(from); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(to, from); err != nil {
				t.Fatal(err)
			}
		}
	}
	// No link lies at or below .beads.
	const links = "a link lies below .beads, so nothing is synced: "
	for name, at := range map[string]string{
		".beads": ".beads", "embeddeddolt": ".beads/embeddeddolt",
		"the database": ".beads/embeddeddolt/beads", ".dolt": ".beads/embeddeddolt/beads/.dolt",
		"any other": ".beads/embeddeddolt/beads/x",
	} {
		t.Run("a link for "+name, func(t *testing.T) {
			w.cache(t)
			defer w.cache(t)
			if name == "any other" {
				extra := filepath.Join(w.scope, at)
				link(t, w.scope, extra)
				defer func() { _ = os.Remove(extra) }()
			} else {
				tell(t, repo, "config", gitConfig+"# x\n")
				defer into(t, at)()
			}
			forget(t, w.dir)
			ans := w.ask(t, moveReq("", "closed"))
			if ans.Error == nil || !strings.HasPrefix(ans.Error.Message, links+at+"; a person can remove it") {
				t.Errorf("got %+v", ans.Error)
			}
			if slices.Contains(w.steps(t), "sync: dolt pull") {
				t.Errorf("pulled: %q", w.steps(t))
			}
		})
	}

	// A cache holds no second one.
	for name, at := range map[string]string{
		"below refs": repoDir + "/refs/x", "below logs": repoDir + "/logs/x", "below the id": cacheDir + "/cdfe",
	} {
		t.Run("a second cache "+name, func(t *testing.T) {
			w.cache(t)
			defer w.cache(t)
			mkdir(t, filepath.Join(w.scope, at, "git-remote-cache", "a", "repo.git"))
			forget(t, w.dir)
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
				"the git cache of the database is not as git writes it: "+at+"/git-remote-cache; a person can remove the folder "+
					cacheDir+", and bd makes it again"+nothing)
		})
	}

	// Only the refs and logs of repo.git may hold any name.
	t.Run("refs beside the repository", func(t *testing.T) {
		w.cache(t)
		defer w.cache(t)
		at := cacheDir + "/cdfe/other/refs"
		mkdir(t, filepath.Join(w.scope, at))
		tell(t, filepath.Join(w.scope, at), "config", "[core]\n\tfsmonitor = x\n")
		wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
			"the git cache of the database is not as git writes it: "+at+"/config; a person can remove the folder "+cacheDir+
				", and bd makes it again"+nothing)
	})

	// The cache is looked at again before the push.
	t.Run("before the push", func(t *testing.T) {
		w.cache(t)
		w.db(t, func(db *fakeDB) { db.Waits = map[string]string{"update": "1500ms"} })
		defer w.db(t, func(db *fakeDB) { db.Waits = nil })
		forget(t, w.dir)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if w.ran(t, "update") {
				if err := os.WriteFile(filepath.Join(repo, "config"), []byte(gitConfig+"# x\n"), 0o600); err != nil {
					t.Error(err)
				}
			}
		}()
		ans := w.ask(t, moveReq("", "closed"))
		<-done
		if ans.Error != nil || !strings.HasPrefix(ans.NotSent, "the git cache of the database is not as git writes it: "+config) || !w.marked(t) {
			t.Errorf("%+v, not sent %q, files %v", ans.Error, ans.NotSent, w.files(t))
		}
		wantSteps(t, w.steps(t), list, "sync: dolt pull", "plain: --json show", "plain: --json update")
	})
}

// The cache begins only right after a .dolt folder: a database named like the cache cannot stand in for it, nor can a
// repeated name further inside confuse where it starts.
func TestCacheIndexIsAnchored(t *testing.T) {
	for _, tc := range []struct {
		rel  string
		want int
	}{
		{".beads/embeddeddolt/data/.dolt/git-remote-cache/aa/repo.git/config", 4},
		{".beads/embeddeddolt/" + cacheName + "/.dolt/git-remote-cache/aa/repo.git/config", 4},
		{".beads/embeddeddolt/" + cacheName + "/.dolt/noms/manifest", -1},
		{".beads/embeddeddolt/data/.dolt/noms/manifest", -1},
		{cacheName, -1},
	} {
		if got := cacheIndex(strings.Split(tc.rel, "/")); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.rel, got, tc.want)
		}
	}
}

// A file that Dolt's own storage makes and removes, outside the cache, does not refuse a healthy sync when it
// vanishes; a missing file that matters still does, through its own check.
func TestAVanishedFileOutsideTheCacheIsNotMissing(t *testing.T) {
	w := newSyncWorld(t)
	w.cache(t)
	// Dolt's own noms storage, elsewhere in the database, outside the cache this check looks at.
	noms := filepath.Join(w.scope, ".beads/embeddeddolt/beads/.dolt/noms")
	mkdir(t, noms)
	tell(t, noms, "manifest", "a Dolt file that this check does not read\n")
	if err := os.Remove(filepath.Join(noms, "manifest")); err != nil {
		t.Fatal(err)
	}
	// The folder vanishing too, as Dolt's garbage collection can do, is also not missing.
	if err := os.RemoveAll(noms); err != nil {
		t.Fatal(err)
	}
	if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil || ans.NotSent != "" {
		t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
	}
}
