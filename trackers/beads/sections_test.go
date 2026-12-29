// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"strings"
	"testing"
)

func TestSplitBodySections(t *testing.T) {
	body := "# Why\n\nDo it.\n\n## Design\n\nTwo-phase.\n\n## Acceptance Criteria\n\n- [ ] Works.\n\n## Related\n\nou-x.1.\n"
	got := splitBodySections(body)
	if got.Design != "Two-phase." || got.Acceptance != "- [ ] Works." {
		t.Errorf("sections: %+v", got)
	}
	if strings.Contains(got.Description, "Two-phase.") || strings.Contains(got.Description, "Works.") {
		t.Errorf("description still holds extracted sections: %q", got.Description)
	}
	if got.Description != "# Why\n\nDo it.\n\n## Related\n\nou-x.1." {
		t.Errorf("description: %q", got.Description)
	}
}

func TestSplitBodySectionsDuplicatedHeading(t *testing.T) {
	body := "## Design\n\nFirst.\n\n## Design\n\nSecond.\n"
	got := splitBodySections(body)
	if got.Design != "" || got.Description != body {
		t.Errorf("duplicated heading must leave body verbatim: %+v", got)
	}
}

func TestSplitBodySectionsNoHeadings(t *testing.T) {
	if got := splitBodySections("plain body"); got != (bodySections{Description: "plain body"}) {
		t.Errorf("no headings: %+v", got)
	}
}

func TestSplitBodySectionsDuplicatedAcceptanceKeepsDesign(t *testing.T) {
	// Duplication is judged per heading: a duplicated Acceptance Criteria
	// stays in the description, while a unique Design is still extracted.
	body := "Intro.\n\n## Design\n\nPlan.\n\n## Acceptance Criteria\n\nOne.\n\n## Acceptance Criteria\n\nTwo.\n"
	got := splitBodySections(body)
	if got.Design != "Plan." || got.Acceptance != "" {
		t.Errorf("sections: %+v", got)
	}
	if !strings.Contains(got.Description, "One.") || !strings.Contains(got.Description, "Two.") {
		t.Errorf("duplicated acceptance left the description: %q", got.Description)
	}
}

func TestSplitBodySectionsHeadingAtEOF(t *testing.T) {
	// A heading with no body is not extracted: nothing is sent as a native
	// field and the heading stays in the description.
	if got := splitBodySections("## Design"); got != (bodySections{Description: "## Design"}) {
		t.Errorf("heading at EOF: %+v", got)
	}
	if got := splitBodySections("Intro.\n\n## Acceptance Criteria\n\n"); got != (bodySections{Description: "Intro.\n\n## Acceptance Criteria\n\n"}) {
		t.Errorf("empty acceptance: %+v", got)
	}
}

func TestSplitBodySectionsTrailingBlankLines(t *testing.T) {
	got := splitBodySections("Intro.\n\n## Design\n\nPlan.\n\n\n")
	if got.Design != "Plan." || got.Description != "Intro." {
		t.Errorf("trailing blank lines: %+v", got)
	}
}

func TestSplitBodySectionsHeadingInFencedCodeBlock(t *testing.T) {
	// Limitation: the parse is line-based, not markdown-aware, so a heading
	// inside a fenced code block counts. Here the fenced heading plus the
	// real one make Design duplicated, so the body stays verbatim.
	body := "```\n## Design\n```\n\n## Design\n\nReal.\n"
	got := splitBodySections(body)
	if got.Design != "" || got.Description != body {
		t.Errorf("fenced heading must count: %+v", got)
	}
}

func TestSplitBodySectionsCaseAndExactness(t *testing.T) {
	// Headings are case-sensitive and must match the whole line.
	body := "## design\n\nLower.\n\n## Design \n\nTrailing space.\n"
	if got := splitBodySections(body); got != (bodySections{Description: body}) {
		t.Errorf("inexact headings: %+v", got)
	}
}

func TestSplitBodySectionsReversedOrder(t *testing.T) {
	body := "## Acceptance Criteria\n\n- [ ] Works.\n\n## Design\n\nPlan.\n"
	got := splitBodySections(body)
	if got.Design != "Plan." || got.Acceptance != "- [ ] Works." || got.Description != "" {
		t.Errorf("reversed order: %+v", got)
	}
}

func TestSplitBodySectionsSubheadingsStayInSection(t *testing.T) {
	body := "## Design\n\n### Detail\n\nDeep.\n\n## Acceptance Criteria\n\n- [ ] Works.\n"
	got := splitBodySections(body)
	if got.Design != "### Detail\n\nDeep." || got.Acceptance != "- [ ] Works." {
		t.Errorf("subheadings: %+v", got)
	}
}

func TestAddTranslatesBodySections(t *testing.T) {
	t.Setenv("PATH", fakeBD(t))
	scope := t.TempDir()
	seedDB(t, scope, fakeDB{Next: 7})
	body := "# Why\n\nDo it.\n\n## Design\n\nTwo-phase.\n\n## Acceptance Criteria\n\n- [ ] Works.\n\n## Related\n\nou-x.1.\n"
	req := addReq(scope, "req-1", "first", &body, "")

	a := Handle(req)
	b := Handle(req)
	if a.Error != nil || b.Error != nil || a.Item == nil || b.Item == nil {
		t.Fatalf("answers: %+v %+v", a, b)
	}
	if a.Item.Key != "bd-7" || a.Item.Key != b.Item.Key {
		t.Errorf("keys %q %q", a.Item.Key, b.Item.Key)
	}
	db := readDB(t, scope)
	if len(db.Issues) != 1 {
		t.Fatalf("db %+v", db.Issues)
	}
	is := db.Issues[0]
	if is.Description != "# Why\n\nDo it.\n\n## Related\n\nou-x.1." || is.Design != "Two-phase." || is.Acceptance != "- [ ] Works." {
		t.Errorf("stored issue %+v", is)
	}
}
