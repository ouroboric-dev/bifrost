// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
	"github.com/ouroboric-dev/gungnir/trackertest"
)

type beadsSetup struct {
	dirs []string
}

func (s *beadsSetup) tempDir() (string, error) {
	dir, err := os.MkdirTemp("", "bifrost-beads-conformance-")
	if err != nil {
		return "", err
	}
	s.dirs = append(s.dirs, dir)
	return dir, nil
}

func writeDB(dir string, db fakeDB) error {
	if err := os.MkdirAll(filepath.Join(dir, ".beads"), 0o750); err != nil {
		return err
	}
	data, err := json.Marshal(db)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ".beads", "fakebd.json"), data, 0o600); err != nil {
		return err
	}
	// metadata.json, as bd itself would write it: a sync refuses a folder without one.
	meta := filepath.Join(dir, ".beads", "metadata.json")
	if _, err := os.Stat(meta); os.IsNotExist(err) {
		return os.WriteFile(meta, []byte(`{"database":"dolt","backend":"dolt","dolt_mode":"embedded","dolt_database":"beads"}`), 0o600)
	}
	return nil
}

// beadsStages is the status the setup seeds for each stage.
var beadsStages = map[string]string{
	"triage": "open", "ready": "ready", "active": "in_progress",
	"review": "review", "done": "closed", "dropped": "dropped",
}

// ygg refuses a map that gives one status to two stages: an added item would count as ready.
func TestSetupStagesAreAMapYggAccepts(t *testing.T) {
	m := gungnir.TrackerStages{}
	for stage, status := range beadsStages {
		m[gungnir.TrackerStage(stage)] = []string{status}
	}
	if err := m.Check(); err != nil {
		t.Fatal(err)
	}
}

func (s *beadsSetup) Seed(_ context.Context, req trackertest.SeedRequest) (trackertest.Seeded, error) {
	dir, err := s.tempDir()
	if err != nil {
		return trackertest.Seeded{}, err
	}
	var seeded trackertest.Seeded
	db := fakeDB{CustomStatuses: []string{"ready", "review", "dropped"}}
	add := func(title, body, stage string) error {
		st, ok := beadsStages[stage]
		if !ok {
			return fmt.Errorf("the stage %q has no bd status", stage)
		}
		k := fmt.Sprintf("bd-%d", len(db.Issues)+1)
		db.Issues = append(db.Issues, fakeIssue{ID: k, Title: title, Description: body, Status: st})
		seeded.Keys = append(seeded.Keys, k)
		seeded.States = append(seeded.States, st)
		return nil
	}
	for _, it := range req.Items {
		if err := add(it.Title, it.Body, string(it.Stage)); err != nil {
			return trackertest.Seeded{}, err
		}
	}
	if req.ManyPages && len(req.Items) > 0 {
		for i := range 120 {
			if err := add(fmt.Sprintf("page filler %d", i+1), "", string(req.Items[0].Stage)); err != nil {
				return trackertest.Seeded{}, err
			}
		}
	}
	db.Next = len(db.Issues) + 1
	if err := writeDB(dir, db); err != nil {
		return trackertest.Seeded{}, err
	}
	seeded.Missing = "bd-999"
	seeded.Target = &gungnir.TrackerTarget{Scope: dir}
	seeded.Token = "not-a-real-token-1234"
	return seeded, nil
}

func (s *beadsSetup) last() (string, error) {
	if len(s.dirs) == 0 {
		return "", fmt.Errorf("nothing is seeded")
	}
	return s.dirs[len(s.dirs)-1], nil
}

func (s *beadsSetup) Inspect(_ context.Context, key string) (trackertest.Inspection, error) {
	dir, err := s.last()
	if err != nil {
		return trackertest.Inspection{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, ".beads", "fakebd.json")) //nolint:gosec // temporary folder
	if err != nil {
		return trackertest.Inspection{}, err
	}
	var db fakeDB
	if err := json.Unmarshal(data, &db); err != nil {
		return trackertest.Inspection{}, err
	}
	for _, is := range db.Issues {
		if is.ID != key {
			continue
		}
		in := trackertest.Inspection{State: is.Status, Title: is.Title, Body: is.Description}
		for _, c := range is.Comments {
			text := c.Text
			if i := strings.LastIndex(text, "\n"+commentMarker); i >= 0 {
				text = text[:i]
			}
			in.Comments = append(in.Comments, text)
		}
		return in, nil
	}
	return trackertest.Inspection{}, fmt.Errorf("%s is not in %s", key, dir)
}

func (s *beadsSetup) Fault(_ context.Context, kind trackertest.FaultKind) (trackertest.FaultPlan, error) {
	switch kind {
	case trackertest.FaultUnreachable:
		dir, err := s.tempDir()
		if err != nil {
			return trackertest.FaultPlan{}, err
		}
		return trackertest.FaultPlan{Target: &gungnir.TrackerTarget{Scope: dir}}, nil
	case trackertest.FaultWriteRefused, trackertest.FaultTransitionRefused:
		dir, err := s.last()
		if err != nil {
			return trackertest.FaultPlan{}, err
		}
		data, err := os.ReadFile(filepath.Join(dir, ".beads", "fakebd.json")) //nolint:gosec // temporary folder
		if err != nil {
			return trackertest.FaultPlan{}, err
		}
		var db fakeDB
		if err := json.Unmarshal(data, &db); err != nil {
			return trackertest.FaultPlan{}, err
		}
		db.RefuseComments = kind == trackertest.FaultWriteRefused
		db.RefuseStatus = kind == trackertest.FaultTransitionRefused
		return trackertest.FaultPlan{}, writeDB(dir, db)
	}
	return trackertest.FaultPlan{}, trackertest.ErrUnsupported
}

func (s *beadsSetup) Cleanup(context.Context) error {
	var first error
	for _, d := range s.dirs {
		if err := os.RemoveAll(d); err != nil && first == nil {
			first = err
		}
	}
	s.dirs = nil
	return first
}

func TestConformance(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bifrost-beads")
	out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "./cmd/bifrost-beads").CombinedOutput() //nolint:gosec // fixed arguments
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	rep := trackertest.Run(t, trackertest.Config{Program: bin, Env: []string{"PATH=" + fakeBD(t)}, Setup: &beadsSetup{}})
	if failed := rep.Failed(); len(failed) > 0 {
		t.Fatalf("failed cases: %+v", failed)
	}
	for _, name := range []string{"rate_limited", "credential_refused"} {
		var seen bool
		for _, c := range rep.Cases {
			if strings.Contains(c.Name, name) {
				seen = true
				if c.Status != trackertest.Skipped {
					t.Errorf("case %s is %s, want skipped", c.Name, c.Status)
				}
			}
		}
		if !seen {
			t.Errorf("no case mentions %s", name)
		}
	}
}

// containerSetup seeds as beadsSetup does, and gives each tracker the settings of an entry that runs containers.
type containerSetup struct{ beadsSetup }

func (s *containerSetup) Seed(ctx context.Context, req trackertest.SeedRequest) (trackertest.Seeded, error) {
	seeded, err := s.beadsSetup.Seed(ctx, req)
	if err == nil {
		seeded.Target.Settings = plainContainer()
	}
	return seeded, err
}

// Fault keeps the settings: an unreachable tracker is a scope folder with no database.
func (s *containerSetup) Fault(ctx context.Context, kind trackertest.FaultKind) (trackertest.FaultPlan, error) {
	plan, err := s.beadsSetup.Fault(ctx, kind)
	if err == nil && plan.Target != nil {
		plan.Target.Settings = plainContainer()
	}
	return plan, err
}

func (s *containerSetup) BadSettings(context.Context) (map[string]string, error) {
	return with(plainContainer(), "image", "-"), nil
}

// TestConformanceInAContainer runs the suite with a container engine and no bd on PATH.
func TestConformanceInAContainer(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bifrost-beads")
	out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "./cmd/bifrost-beads").CombinedOutput() //nolint:gosec // fixed arguments
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	engine := fakeEngine(t)
	env := []string{"PATH=" + engine, "HOME=" + t.TempDir()}
	rep := trackertest.Run(t, trackertest.Config{Program: bin, Env: env, Setup: &containerSetup{}})
	if failed := rep.Failed(); len(failed) > 0 {
		t.Fatalf("failed cases: %+v", failed)
	}
	for _, c := range rep.Cases {
		if strings.Contains(c.Name, "settings-refused") && c.Status != trackertest.Passed {
			t.Errorf("case %s is %s: %s", c.Name, c.Status, c.Reason)
		}
	}
	if len(runs(podmanCalls(t, engine))) == 0 {
		t.Error("no container was started")
	}
}

// syncSetup seeds as beadsSetup does, for an entry that syncs in containers: a database whose remote is the named one,
// and a state folder of its own for each.
type syncSetup struct {
	beadsSetup
	in map[string]string
}

func (s *syncSetup) Seed(ctx context.Context, req trackertest.SeedRequest) (trackertest.Seeded, error) {
	seeded, err := s.beadsSetup.Seed(ctx, req)
	if err != nil {
		return seeded, err
	}
	seeded.Target.Settings = s.in
	return seeded, s.change(func(db *fakeDB) { db.Remotes = []fakeRemote{{"origin", testRemote}} })
}

// change changes the database that was seeded last.
func (s *syncSetup) change(change func(*fakeDB)) error {
	dir, err := s.last()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, ".beads", "fakebd.json")) //nolint:gosec // temporary folder
	if err != nil {
		return err
	}
	var db fakeDB
	if err := json.Unmarshal(data, &db); err != nil {
		return err
	}
	change(&db)
	return writeDB(dir, db)
}

func (s *syncSetup) Fault(ctx context.Context, kind trackertest.FaultKind) (trackertest.FaultPlan, error) {
	down := fakeStep{Code: 1, Say: "Error: the remote hung up"}
	switch kind {
	case trackertest.FaultNotSent:
		return trackertest.FaultPlan{}, s.change(func(db *fakeDB) { db.Push = down })
	case trackertest.FaultStale:
		return trackertest.FaultPlan{}, s.change(func(db *fakeDB) { db.Pull = down })
	}
	plan, err := s.beadsSetup.Fault(ctx, kind)
	if err == nil && plan.Target != nil {
		plan.Target.Settings = s.in
	}
	return plan, err
}

func (s *syncSetup) BadSettings(context.Context) (map[string]string, error) {
	return with(s.in, "image", "-"), nil
}

// TestConformanceWithSync runs the suite for an entry that syncs, with a fake engine and a fake agent.
func TestConformanceWithSync(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bifrost-beads")
	out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "./cmd/bifrost-beads").CombinedOutput() //nolint:gosec // fixed arguments
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	engine := fakeEngine(t)
	if err := os.WriteFile(filepath.Join(engine, "ssh-add"), []byte(fakeSSHAdd), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	tell(t, engine, "keys", theKey)
	home := t.TempDir()
	setup := &syncSetup{in: with(syncingContainer(), "socket", home+"/agent.sock")}
	env := []string{"PATH=" + engine, "HOME=" + home}
	rep := trackertest.Run(t, trackertest.Config{Program: bin, Env: env, Setup: setup})
	if failed := rep.Failed(); len(failed) > 0 {
		t.Fatalf("failed cases: %+v", failed)
	}
	wanted := map[string]bool{"settings-refused": true, "not-sent": true, "stale-read": true}
	for _, c := range rep.Cases {
		for name := range wanted {
			if strings.Contains(c.Name, name) {
				delete(wanted, name)
				if c.Status != trackertest.Passed {
					t.Errorf("case %s is %s: %s", c.Name, c.Status, c.Reason)
				}
			}
		}
	}
	if len(wanted) > 0 {
		t.Errorf("no case mentions %v", wanted)
	}
}
