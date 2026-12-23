// SPDX-License-Identifier: AGPL-3.0-only

package github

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

	beads := strings.Index(doc, "## bifrost-beads")
	section := strings.Index(doc, "## bifrost-github")
	if beads < 0 || section < 0 || section < beads {
		t.Fatalf("## bifrost-github (%d) must come after ## bifrost-beads (%d)", section, beads)
	}

	resp := strings.Index(doc, "## Responsibilities")
	next := strings.Index(doc[resp+1:], "\n## ")
	if resp < 0 || next < 0 {
		t.Fatal("no ## Responsibilities section")
	}
	if !strings.Contains(doc[resp:resp+1+next], "trackers/github/") {
		t.Error("§Responsibilities does not name trackers/github/")
	}

	body := doc[section:]
	for _, want := range []string{
		"tracker.type: github", "owner/repo", "mapped_states", "closed:not_planned",
		"admin rights", "never in a sandbox", "fake GitHub API", "GitHub Enterprise is not tested",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q", want)
		}
	}
}
