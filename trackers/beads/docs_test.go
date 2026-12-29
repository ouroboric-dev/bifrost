// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"os"
	"strings"
	"testing"
)

func TestArchitectureDocs(t *testing.T) {
	raw, err := os.ReadFile("../../docs/architecture.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)

	if !strings.HasPrefix(doc, "---\n") {
		t.Fatal("the file does not start with front matter")
	}
	end := strings.Index(doc[4:], "\n---\n")
	if end < 0 {
		t.Fatal("the front matter is not closed")
	}
	front := doc[4 : 4+end]
	for _, key := range []string{"title:", "status:", "date:"} {
		if !strings.Contains(front, key) {
			t.Errorf("front matter lacks %s", key)
		}
	}

	backlog := strings.Index(doc, "## bifrost-backlog")
	section := strings.Index(doc, "## bifrost-beads")
	if backlog < 0 || section < 0 || section < backlog {
		t.Fatalf("## bifrost-beads (%d) must come after ## bifrost-backlog (%d)", section, backlog)
	}
	body := doc[section:]
	for _, want := range []string{"tracker.type: beads", "trackers/beads/", "custom", "an example name", "fake bd", "cannot be undone"} {
		if !strings.Contains(doc, want) {
			t.Errorf("the docs lack %q", want)
		}
	}
	for _, want := range []string{"tracker.type: beads", "custom", "an example name", "fake bd", "cannot be undone"} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q", want)
		}
	}
	for _, want := range []string{"triage: [open]", "ready: [ready]"} {
		if !strings.Contains(body, want) {
			t.Errorf("the section's example map lacks %q", want)
		}
	}
	for _, want := range []string{"passes `labels`, `type`, `parent` and `depends_on` on create", "added as a further comment", "bd 1.4.2", "bd metrics off",
		"whole id", "still `open`"} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q", want)
		}
	}
	if strings.Contains(doc, "tested with") {
		t.Error("the docs name a tested version")
	}
}
