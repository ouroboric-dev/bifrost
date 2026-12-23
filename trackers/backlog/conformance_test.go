// SPDX-License-Identifier: AGPL-3.0-only

package backlog

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
	"github.com/ouroboric-dev/gungnir/trackertest"
)

type backlogSetup struct {
	dirs []string
}

func (s *backlogSetup) Seed(_ context.Context, req trackertest.SeedRequest) (trackertest.Seeded, error) {
	dir, err := os.MkdirTemp("", "bifrost-backlog-conformance-")
	if err != nil {
		return trackertest.Seeded{}, err
	}
	s.dirs = append(s.dirs, dir)
	var seeded trackertest.Seeded
	var sb strings.Builder
	n := 0
	addItem := func(title, body, state string) {
		n++
		k := fmt.Sprintf("B-%03d", n)
		seeded.Keys = append(seeded.Keys, k)
		seeded.States = append(seeded.States, state)
		fmt.Fprintf(&sb, "### %s: %s\n\n- **Stage:** %s\n%s\n%s\n%s\n\n", k, title, state, bodyOpen, body, bodyClose)
	}
	for _, it := range req.Items {
		addItem(it.Title, it.Body, string(it.Stage))
	}
	if req.ManyPages && len(req.Items) > 0 {
		for i := range 30 {
			addItem(fmt.Sprintf("page filler %d", i+1), "", string(req.Items[0].Stage))
		}
	}
	content := fmt.Sprintf("# Backlog\n\nNext id: B-%03d\n\n## Open\n\n%s## Done\n", n+1, sb.String())
	if err := os.WriteFile(filepath.Join(dir, "backlog.md"), []byte(content), 0o600); err != nil { //nolint:gosec // temporary folder
		return trackertest.Seeded{}, err
	}
	seeded.Missing = "B-999"
	seeded.Target = &gungnir.TrackerTarget{Scope: dir}
	seeded.Token = "not-a-real-token-1234"
	return seeded, nil
}

func (s *backlogSetup) Inspect(_ context.Context, key string) (trackertest.Inspection, error) {
	if len(s.dirs) == 0 {
		return trackertest.Inspection{}, fmt.Errorf("nothing is seeded")
	}
	dir := s.dirs[len(s.dirs)-1]
	data, err := os.ReadFile(filepath.Join(dir, "backlog.md")) //nolint:gosec // temporary folder
	if err != nil {
		return trackertest.Inspection{}, err
	}
	for _, it := range parse(data).items {
		if it.key != key {
			continue
		}
		state, _ := it.usable()
		return trackertest.Inspection{State: state, Comments: it.comments, Title: it.title, Body: it.body}, nil
	}
	return trackertest.Inspection{}, fmt.Errorf("%s is not in %s", key, dir)
}

func (s *backlogSetup) Fault(context.Context, trackertest.FaultKind) (trackertest.FaultPlan, error) {
	return trackertest.FaultPlan{}, trackertest.ErrUnsupported
}

func (s *backlogSetup) Cleanup(context.Context) error {
	var first error
	for _, d := range s.dirs {
		if err := os.RemoveAll(d); err != nil && first == nil {
			first = err
		}
	}
	s.dirs = nil
	return first
}

// buildProgram builds the adapter into a temporary folder that the test removes.
func buildProgram(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bifrost-backlog")
	out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "./cmd/bifrost-backlog").CombinedOutput() //nolint:gosec // fixed arguments
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestConformance(t *testing.T) {
	rep := trackertest.Run(t, trackertest.Config{Program: buildProgram(t), Setup: &backlogSetup{}})
	if failed := rep.Failed(); len(failed) > 0 {
		t.Fatalf("failed cases: %+v", failed)
	}
}
