// SPDX-License-Identifier: AGPL-3.0-only

package beads

import "strings"

// bodySections is a body split into the description bd keeps and the native
// fields it has of its own.
type bodySections struct {
	Description, Design, Acceptance string
}

// splitBodySections extracts exactly one "## Design" section and exactly one
// "## Acceptance Criteria" section from body. Headings are case-sensitive
// and must match a whole line. A heading that is missing, duplicated or
// empty leaves its section empty and its text in Description, so a body with
// no extraction at all comes back byte-identical. Every other line, in
// order, becomes Description.
//
// The parse is a deterministic line scan, not markdown parsing: a heading
// inside a fenced code block still counts as a heading. A section runs to
// the next level-one or level-two heading, so a "## Related" after an
// extracted section stays in the description and a "### " subheading stays
// in its section.
func splitBodySections(body string) bodySections {
	lines := strings.Split(body, "\n")
	// extract finds heading's unique occurrence, if any, and returns the
	// section's content and the line range [start, end) it occupies.
	extract := func(heading string) (content string, start, end int, ok bool) {
		start, count := -1, 0
		for i, line := range lines {
			if line == heading {
				start, count = i, count+1
			}
		}
		if count != 1 {
			return "", -1, 0, false
		}
		end = len(lines)
		for i := start + 1; i < len(lines); i++ {
			if strings.HasPrefix(lines[i], "# ") || strings.HasPrefix(lines[i], "## ") {
				end = i
				break
			}
		}
		content = strings.TrimSpace(strings.Join(lines[start+1:end], "\n"))
		if content == "" {
			return "", -1, 0, false
		}
		return content, start, end, true
	}

	design, dStart, dEnd, hasDesign := extract("## Design")
	acceptance, aStart, aEnd, hasAcceptance := extract("## Acceptance Criteria")
	if !hasDesign && !hasAcceptance {
		return bodySections{Description: body}
	}
	dropped := make([]bool, len(lines))
	for _, r := range [][2]int{{dStart, dEnd}, {aStart, aEnd}} {
		if r[0] < 0 {
			continue
		}
		for i := r[0]; i < r[1]; i++ {
			dropped[i] = true
		}
	}
	kept := make([]string, 0, len(lines))
	for i, line := range lines {
		if !dropped[i] {
			kept = append(kept, line)
		}
	}
	return bodySections{
		Description: strings.TrimSpace(strings.Join(kept, "\n")),
		Design:      design,
		Acceptance:  acceptance,
	}
}
