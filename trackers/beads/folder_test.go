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

// A sync runs only with the files of .beads that the adapter knows.
func TestTheFilesOfBeadsThatASyncRunsWith(t *testing.T) {
	const remote = testRemote
	metadata := `{"database":"beads.db","backend":"dolt","dolt_mode":"embedded","dolt_database":"beads",` +
		`"project_id":"0f6c-1","last_bd_version":"1.4.2","stale_closed_issues_days":3,"deletions_retention_days":3}`
	healthy := map[string]map[string]string{
		"nothing": {},
		"as bd writes them": {
			"config.yaml":   "# Beads\n\n# export.auto: true\nsync:\n  # the tracker\n  remote: \"" + remote + "\"\nissue-prefix: \"data\"\n",
			"metadata.json": metadata,
		},
		"one line": {"config.yaml": "sync.remote: " + remote + "\n"},
		// The settings that the company's script takes, check_folder.py's two lists.
		"after bd config set":       {"config.yaml": "sync:\n  remote: \"" + remote + "\"\nvalidation:\n    on-create: warn\n    on-close: warn\n    on-sync: warn\ncreate:\n    require-description: true\nhierarchy:\n    max-depth: 4\nlist:\n    limit: 20\nagent:\n    profile: team\nactor: \"A B\"\noutput.title-length: 80\nimport.auto: true\nprime.max-memories: 5\nprime.max-memory-chars: 100\nprime:\n  disabled: true\nmemories.budget-chars: 100\ndolt:\n    auto-commit: \"on\"\n    auto-push: false\nbackup:\n  enabled: false\n  git-push: false\nexport:\n    auto: false\n    git-add: false\nissue-prefix: tt\n"},
		"a healthy list of remotes": {"embeddeddolt/beads/.dolt/repo_state.json": `{"head":"h","remotes":{"origin":{"name":"origin","url":"` + remote + `","fetch_specs":[],"params":{}}},"backups":{},"branches":{"Main":{"head":"h","remote":"origin"},"main":{}}}`},
		"an empty database config":  {"embeddeddolt/beads/.dolt/config.json": `{}`},
	}
	refused := map[string]struct{ file, text, why string }{
		".env":               {".env", "BD_EXPORT_AUTO=true\n", "is there"},
		"redirect":           {"redirect", "../x\n", "is there"},
		"local config":       {"config.local.yaml", "", "is there"},
		"an old config":      {"config.json", "{}", "is there"},
		"a .git beside them": {".git", "gitdir: x\n", "is there"},
		"git-add":            {"config.yaml", "export.git-add: true\n", "sets export.git-add"},
		"a nested key":       {"config.yaml", "export:\n  git-add: true\n", "sets export.git-add"},
		"export on":          {"config.yaml", "export.auto: true\n", "sets export.auto"},
		"a push by itself":   {"config.yaml", "dolt:\n  auto-push: true\n", "sets dolt.auto-push"},
		"a path as a value":  {"config.yaml", "actor: /data/x\n", "sets actor"},
		"a map in braces":    {"config.yaml", "export: {auto: true}\n", "sets export"},
		"nested, no section": {"config.yaml", "  remote: x\n", "holds a line that is no setting"},
		"a key twice":        {"metadata.json", `{"dolt_mode":"server","dolt_mode":"embedded"}`, "has a key twice"},
		"another sync key":   {"config.yaml", "sync:\n  x: 1\n", "sets sync.x"},
		"another remote":     {"config.yaml", "sync.remote: git+ssh://git@example.net/t.git\n", "sets sync.remote"},
		"shared server":      {"config.yaml", "dolt.shared-server: true\n", "sets dolt.shared-server"},
		"after a return":     {"config.yaml", "# x\rexport.git-add: true\n", "holds a character that a sync does not read"},
		"after a separator":  {"config.yaml", "# x\u2028export.git-add: true\n", "holds a character that a sync does not read"},
		"a flow":             {"config.yaml", "{export: {git-add: true}}\n", "holds a line that is no setting"},
		"a second document":  {"config.yaml", "---\n", "holds a line that is no setting"},
		"a server":           {"metadata.json", `{"dolt_mode":"server"}`, "sets dolt_mode"},
		"a server's host":    {"metadata.json", `{"dolt_server_host":"example.net"}`, "sets dolt_server_host"},
		"a data folder":      {"metadata.json", `{"dolt_data_dir":"/data/x"}`, "sets dolt_data_dir"},
		"another backend":    {"metadata.json", `{"backend":"postgres"}`, "sets backend"},
		"another case":       {"metadata.json", `{"Dolt_Mode":"server"}`, "sets Dolt_Mode"},
		"a path":             {"metadata.json", `{"dolt_database":"../x"}`, "sets dolt_database"},
		"the cache's name":   {"metadata.json", `{"database":"` + cacheName + `"}`, "sets database"},
		"no object":          {"metadata.json", `[]`, "cannot be read"},
	}
	beads := func(w *syncWorld, name string) string { return filepath.Join(w.scope, ".beads", name) }
	put := func(t *testing.T, w *syncWorld, name, text string) {
		t.Helper()
		mkdir(t, filepath.Dir(beads(w, name)))
		tell(t, filepath.Dir(beads(w, name)), filepath.Base(name), text)
	}
	for name, files := range healthy {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			for file, text := range files {
				put(t, w, file, text)
			}
			if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil || ans.NotSent != "" {
				t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
			}
		})
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			put(t, w, tc.file, tc.text)
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
				"nothing is synced: .beads/"+tc.file+" "+tc.why+"; a person can change or remove it"+nothing)
			if slices.Contains(w.steps(t), "sync: dolt pull") {
				t.Errorf("pulled: %q", w.steps(t))
			}
		})
	}
	// A folder without metadata.json is refused with a plain message, not "bd did not answer in time".
	t.Run("no metadata.json", func(t *testing.T) {
		w := newSyncWorld(t)
		if err := os.Remove(beads(w, "metadata.json")); err != nil {
			t.Fatal(err)
		}
		wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
			"nothing is synced: .beads/metadata.json is not there; a person can change or remove it"+nothing)
	})
	// A key set in a database's own Dolt config refuses a sync, whatever metadata.json says of the database.
	const db = "embeddeddolt/beads/.dolt/"
	const other = "nothing is synced: .beads/"
	noRemote := db + "repo_state.json does not have exactly the remote origin at the address that the setting remote names; a person can correct the remotes with bd dolt remote"
	state := func(remotes string) string { return `{"remotes":{` + remotes + `}}` }
	at := func(name, url string) string { return `"` + name + `":{"url":"` + url + `"}` }
	for name, tc := range map[string]struct {
		files map[string]string
		why   string
	}{
		"a dolt config, no database named": {map[string]string{"metadata.json": `{"dolt_mode":"embedded"}`, db + "config.json": `{"metrics.host":"x"}`},
			db + "config.json sets metrics.host; a person can change or remove it"},
		"a dolt config, database alone": {map[string]string{"metadata.json": `{"database":"dolt"}`, db + "config.json": `{"metrics.host":"x"}`},
			db + "config.json sets metrics.host; a person can change or remove it"},
		"a second database": {map[string]string{"embeddeddolt/other/.dolt/config.json": `{"a":"b"}`},
			"embeddeddolt/other/.dolt/config.json sets a; a person can change or remove it"},
		"a dolt config with a key twice": {map[string]string{db + "config.json": `{"a":1,"a":2}`},
			db + "config.json has a key twice; a person can change or remove it"},
		"no remote":             {map[string]string{db + "repo_state.json": state("")}, noRemote},
		"a second remote":       {map[string]string{db + "repo_state.json": state(at("origin", remote) + "," + at("x", "file:///data/x"))}, noRemote},
		"another address":       {map[string]string{db + "repo_state.json": state(at("origin", "file:///data/x"))}, noRemote},
		"a second list by case": {map[string]string{db + "repo_state.json": `{"remotes":{` + at("origin", remote) + `},"Remotes":{}}`}, noRemote},
		"an address by case":    {map[string]string{db + "repo_state.json": `{"remotes":{"origin":{"url":"` + remote + `","URL":"x"}}}`}, noRemote},
		"a list twice":          {map[string]string{db + "repo_state.json": `{"remotes":{},"remotes":{` + at("origin", remote) + `}}`}, noRemote},
		"a database named as the cache": {map[string]string{"embeddeddolt/git-remote-cache/.dolt/x": ""},
			"embeddeddolt/git-remote-cache is a database with the name of the git cache; a person can rename it"},
		"one lower down": {map[string]string{"embeddeddolt/a/git-remote-cache/.dolt/x": ""},
			"embeddeddolt/a/git-remote-cache is a database with the name of the git cache; a person can rename it"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			for file, text := range tc.files {
				put(t, w, file, text)
			}
			wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable, other+tc.why+nothing)
			if slices.Contains(w.steps(t), "sync: dolt pull") {
				t.Errorf("pulled: %q", w.steps(t))
			}
		})
	}
	t.Run("a pipe for a config", func(t *testing.T) {
		w := newSyncWorld(t)
		if err := syscall.Mkfifo(beads(w, "config.yaml"), 0o600); err != nil {
			t.Fatal(err)
		}
		wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
			"nothing is synced: .beads/config.yaml cannot be read; a person can change or remove it"+nothing)
	})
	t.Run("a remote added before the push", func(t *testing.T) {
		w := newSyncWorld(t)
		w.db(t, func(db *fakeDB) { db.Waits = map[string]string{"update": "1500ms"} })
		mkdir(t, filepath.Dir(beads(w, db+"repo_state.json")))
		done := make(chan struct{})
		go func() {
			defer close(done)
			if w.ran(t, "update") {
				if err := os.WriteFile(beads(w, db+"repo_state.json"), []byte(state(at("origin", "file:///data/x"))), 0o600); err != nil {
					t.Error(err)
				}
			}
		}()
		ans := w.ask(t, moveReq("", "closed"))
		<-done
		if ans.Error != nil || !strings.Contains(ans.NotSent, "does not have exactly the remote origin") || !w.marked(t) || slices.Contains(w.steps(t), "sync: dolt push") {
			t.Errorf("%+v, not sent %q, %q", ans.Error, ans.NotSent, w.steps(t))
		}
	})
	// The work runs between the pull and the push.
	t.Run("before the push", func(t *testing.T) {
		w := newSyncWorld(t)
		w.db(t, func(db *fakeDB) { db.Waits = map[string]string{"update": "1500ms"} })
		done := make(chan struct{})
		go func() {
			defer close(done)
			if w.ran(t, "update") {
				if err := os.WriteFile(beads(w, ".env"), nil, 0o600); err != nil {
					t.Error(err)
				}
			}
		}()
		ans := w.ask(t, moveReq("", "closed"))
		<-done
		const want = "nothing is synced: .beads/.env is there"
		if ans.Error != nil || len(ans.NotSent) < len(want) || ans.NotSent[:len(want)] != want || !w.marked(t) {
			t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
		}
	})
}
