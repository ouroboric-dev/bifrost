// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type fakeDep struct {
	IssueID     string `json:"issue_id"`
	DependsOnID string `json:"depends_on_id"`
	Type        string `json:"type"`
}

type fakeComment struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

type fakeIssue struct {
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Design      string        `json:"design,omitempty"`
	Acceptance  string        `json:"acceptance_criteria,omitempty"`
	Status      string        `json:"status"`
	Priority    *int          `json:"priority,omitempty"`
	Labels      []string      `json:"labels,omitempty"`
	IssueType   string        `json:"issue_type,omitempty"`
	Parent      string        `json:"parent,omitempty"`
	Deps        []fakeDep     `json:"dependencies,omitempty"`
	ExternalRef string        `json:"external_ref,omitempty"`
	Comments    []fakeComment `json:"comments,omitempty"`
}

type fakeRemote struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type fakeStep struct {
	Say    string      `json:"say,omitempty"`
	Code   int         `json:"code,omitempty"`
	Wait   string      `json:"wait,omitempty"`
	Brings []fakeIssue `json:"brings,omitempty"`
}

type fakeDB struct {
	Next           int         `json:"next"`
	CustomStatuses []string    `json:"custom_statuses"`
	RefuseStatus   bool        `json:"refuse_status"`
	RefuseComments bool        `json:"refuse_comments"`
	Issues         []fakeIssue `json:"issues"`

	Remotes []fakeRemote `json:"remotes,omitempty"`
	// RemoteList is what "dolt remote list" prints as it stands, in place of Remotes.
	RemoteList string            `json:"remote_list,omitempty"`
	Pull       fakeStep          `json:"pull,omitempty"`
	Push       fakeStep          `json:"push,omitempty"`
	Waits      map[string]string `json:"waits,omitempty"`
	Sent       []fakeIssue       `json:"sent,omitempty"`
}

type fakeCall struct {
	Dir      string   `json:"dir"`
	BeadsDir string   `json:"beads_dir"`
	BeadsDB  string   `json:"beads_db"`
	HasToken bool     `json:"has_token"`
	Sock     string   `json:"sock"`
	Args     []string `json:"args"`
}

// fakeBD builds the fake bd and returns the folder that holds it.
func fakeBD(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out, err := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(dir, "bd"), "./internal/fakebd").CombinedOutput() //nolint:gosec // builds the fake bd from a fixed path
	if err != nil {
		t.Fatalf("building the fake bd: %v\n%s", err, out)
	}
	return dir
}

func seedDB(t *testing.T, scope string, db fakeDB) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(scope, ".beads"), 0o750); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scope, ".beads", "fakebd.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// metadata.json, as bd itself would write it: a sync refuses a folder without one.
	meta := filepath.Join(scope, ".beads", "metadata.json")
	if _, err := os.Stat(meta); os.IsNotExist(err) {
		if err := os.WriteFile(meta, []byte(`{"database":"dolt","backend":"dolt","dolt_mode":"embedded","dolt_database":"beads"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readDB(t *testing.T, scope string) fakeDB {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(scope, ".beads", "fakebd.json")) //nolint:gosec // test file in a temporary folder
	if err != nil {
		t.Fatal(err)
	}
	var db fakeDB
	if err := json.Unmarshal(data, &db); err != nil {
		t.Fatal(err)
	}
	return db
}

func readCalls(t *testing.T, scope string) []fakeCall {
	t.Helper()
	f, err := os.Open(filepath.Join(scope, ".beads", "fakebd-calls.jsonl")) //nolint:gosec // test file in a temporary folder
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var calls []fakeCall
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var c fakeCall
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, c)
	}
	return calls
}
