// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

// The forms of a git config of the cache that git does not write, and one that it does.
func TestTheExactFormOfAGitConfig(t *testing.T) {
	w := newSyncWorld(t)
	repo := filepath.Join(w.scope, repoDir)
	ask := func(t *testing.T, config string) gungnir.TrackerAnswer {
		t.Helper()
		w.cache(t)
		tell(t, repo, "config", config)
		forget(t, w.dir)
		return w.ask(t, moveReq("", "closed"))
	}
	if ans := ask(t, strings.Replace(gitConfig, "filemode = true", "filemode = false", 1)); ans.Error != nil || ans.NotSent != "" {
		t.Errorf("filemode = false, which git writes, is refused: %+v", ans.Error)
	}
	for name, config := range map[string]string{
		"carriage returns":         strings.ReplaceAll(gitConfig, "\n", "\r\n"),
		"one carriage return":      strings.Replace(gitConfig, "bare = true\n", "bare = true\r\n", 1),
		"an empty line before":     "\n" + gitConfig,
		"an empty line after":      gitConfig + "\n",
		"an empty line inside":     strings.Replace(gitConfig, "[remote", "\n[remote", 1),
		"a key before any section": "\tbare = true\n" + gitConfig,
	} {
		t.Run(name, func(t *testing.T) {
			ans := ask(t, config)
			if ans.Error == nil || !strings.HasPrefix(ans.Error.Message, "the git cache of the database is not as git writes it: "+repoDir+"/config; ") {
				t.Errorf("got %+v", ans.Error)
			}
		})
	}
}

// The forms of the files of .beads that a sync does not read.
func TestTheEdgesOfTheFilesOfBeads(t *testing.T) {
	const db = "embeddeddolt/beads/.dolt/"
	state := `{"remotes":{"origin":{"name":"origin","url":"` + testRemote + `","fetch_specs":[],"params":{}}},"backups":{"b":{"Name":"b"}}}`
	for name, tc := range map[string]struct{ file, text, why string }{
		"not UTF-8":                    {"config.yaml", "# \xff\n", "holds a character that a sync does not read"},
		"a setting with no value":      {"config.yaml", "actor:\n", "sets actor"},
		"nested after a plain key":     {"config.yaml", "validation:\n  on-close: warn\nactor: a\n  on-create: warn\n", "holds a line that is no setting"},
		"a long config.yaml":           {"config.yaml", strings.Repeat("# x\n", 1<<14+1), "cannot be read"},
		"a long metadata.json":         {"metadata.json", "{}" + strings.Repeat(" ", 64<<10), "cannot be read"},
		"a project id that is no text": {"metadata.json", `{"project_id":1}`, "sets project_id"},
		"a dolt config, no object":     {db + "config.json", `[]`, "cannot be read"},
		"a long dolt config":           {db + "config.json", "{}" + strings.Repeat(" ", 64<<10), "cannot be read"},
		"a backup's field by case":     {db + "repo_state.json", state, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			path := filepath.Join(w.scope, ".beads", tc.file)
			mkdir(t, filepath.Dir(path))
			tell(t, filepath.Dir(path), filepath.Base(path), tc.text)
			want := "nothing is synced: .beads/" + tc.file + " " + tc.why + "; a person can change or remove it" + nothing
			if tc.why == "" {
				want = "nothing is synced: .beads/" + tc.file + " does not have exactly the remote origin at the address that the " +
					"setting remote names; a person can correct the remotes with bd dolt remote" + nothing
			}
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable, want)
		})
	}
}

func TestAFolderThatCannotBeSearched(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a folder of any mode")
	}
	for name, tc := range map[string]struct{ folder, want string }{
		"outside the cache": {"other/closed", "the scope folder cannot be searched for the git cache of the database: other/closed"},
		"inside the cache": {repoDir + "/closed", "the git cache of the database is not as git writes it: " + repoDir +
			"/closed; a person can remove the folder " + cacheDir + ", and bd makes it again"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			w.cache(t)
			folder := filepath.Join(w.scope, tc.folder)
			mkdir(t, folder+"/x")
			if err := os.Chmod(folder, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(folder, 0o700) }) //nolint:gosec // back, so that the folder can be removed
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable, tc.want+nothing)
		})
	}
}

// A name from the folder reaches a message with no control or format character.
func TestAMessageShowsNoControlCharacterOfAName(t *testing.T) {
	w := newSyncWorld(t)
	w.cache(t)
	const dir = repoDir + "/remotes/"
	mkdir(t, filepath.Join(w.scope, dir))
	tell(t, filepath.Join(w.scope, dir), "a\x1b[31m\nb\u202ec", "x")
	wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
		"the git cache of the database is not as git writes it: "+dir+"a?[31m?b?c; a person can remove the folder "+cacheDir+
			", and bd makes it again"+nothing)
}

func TestAFileInPlaceOfTheGitCache(t *testing.T) {
	w := newSyncWorld(t)
	w.cache(t)
	if err := os.RemoveAll(filepath.Join(w.scope, cacheDir)); err != nil {
		t.Fatal(err)
	}
	tell(t, filepath.Join(w.scope, filepath.Dir(cacheDir)), filepath.Base(cacheDir), "x")
	wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
		"the git cache of the database is not as git writes it: "+cacheDir+"; a person can remove the folder "+cacheDir+
			", and bd makes it again"+nothing)
}
