// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"os"
	"path/filepath"
	"slices"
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
	}
	refused := map[string]struct{ file, text, why string }{
		".env":              {".env", "BD_EXPORT_AUTO=true\n", "is there"},
		"redirect":          {"redirect", "../x\n", "is there"},
		"local config":      {"config.local.yaml", "", "is there"},
		"an old config":     {"config.json", "{}", "is there"},
		"git-add":           {"config.yaml", "export.git-add: true\n", "sets export.git-add"},
		"a nested key":      {"config.yaml", "export:\n  git-add: true\n", "sets export"},
		"another sync key":  {"config.yaml", "sync:\n  x: 1\n", "sets x"},
		"another remote":    {"config.yaml", "sync.remote: git+ssh://git@example.net/t.git\n", "sets sync.remote"},
		"shared server":     {"config.yaml", "dolt.shared-server: true\n", "sets dolt.shared-server"},
		"after a return":    {"config.yaml", "# x\rexport.git-add: true\n", "holds a character that a sync does not read"},
		"after a separator": {"config.yaml", "# x\u2028export.git-add: true\n", "holds a character that a sync does not read"},
		"a flow":            {"config.yaml", "{export: {git-add: true}}\n", "holds a line that is no setting"},
		"a second document": {"config.yaml", "---\n", "holds a line that is no setting"},
		"a server":          {"metadata.json", `{"dolt_mode":"server"}`, "sets dolt_mode"},
		"a server's host":   {"metadata.json", `{"dolt_server_host":"example.net"}`, "sets dolt_server_host"},
		"a data folder":     {"metadata.json", `{"dolt_data_dir":"/data/x"}`, "sets dolt_data_dir"},
		"another backend":   {"metadata.json", `{"backend":"postgres"}`, "sets backend"},
		"another case":      {"metadata.json", `{"Dolt_Mode":"server"}`, "sets Dolt_Mode"},
		"a path":            {"metadata.json", `{"dolt_database":"../x"}`, "sets dolt_database"},
		"the cache's name":  {"metadata.json", `{"database":"` + cacheName + `"}`, "sets database"},
		"no object":         {"metadata.json", `[]`, "cannot be read"},
	}
	beads := func(w *syncWorld, name string) string { return filepath.Join(w.scope, ".beads", name) }
	for name, files := range healthy {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			for file, text := range files {
				tell(t, filepath.Dir(beads(w, file)), file, text)
			}
			if ans := w.ask(t, moveReq("", "closed")); ans.Error != nil || ans.NotSent != "" {
				t.Errorf("%+v, not sent %q", ans.Error, ans.NotSent)
			}
		})
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			tell(t, filepath.Dir(beads(w, tc.file)), tc.file, tc.text)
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
	// A key set in the database's own Dolt config refuses a sync, the same as one set in config.yaml or metadata.json.
	t.Run("a dolt config", func(t *testing.T) {
		w := newSyncWorld(t)
		mkdir(t, filepath.Join(w.scope, ".beads", "embeddeddolt", "data", ".dolt"))
		tell(t, filepath.Join(w.scope, ".beads", "embeddeddolt", "data", ".dolt"), "config.json", `{"metrics.host":"example.net"}`)
		wantRefusal(t, w.ask(t, moveReq("", "closed")), gungnir.TrackerErrorUnreachable,
			"nothing is synced: .beads/embeddeddolt/data/.dolt/config.json sets metrics.host; a person can change or remove it"+nothing)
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
