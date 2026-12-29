// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/ouroboric-dev/gungnir"
)

// bdDep is a dependency. list gives the link (issue_id, depends_on_id, type); show gives the issue it points at,
// with its id and the dependency_type.
type bdDep struct {
	DependsOnID    string `json:"depends_on_id"`
	Type           string `json:"type"`
	ID             string `json:"id"`
	DependencyType string `json:"dependency_type"`
}

// target is the issue depended on, and the type of the dependency.
func (d bdDep) target() (string, string) {
	if d.DependsOnID != "" {
		return d.DependsOnID, d.Type
	}
	return d.ID, d.DependencyType
}

// bdIssue is one issue as bd prints it.
//
// The issue's type is read from either of the two spellings bd has been seen
// to use for it, "issue_type" and "type"; no trial against bd 1.4.2 in this
// repo evidences one spelling alone, so the adapter takes both and prefers
// "issue_type" when both are present.
type bdIssue struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Status       string   `json:"status"`
	Priority     *int     `json:"priority"`
	Labels       []string `json:"labels"`
	IssueType    string   `json:"issue_type"`
	Type         string   `json:"type"`
	Parent       string   `json:"parent"`
	Dependencies []bdDep  `json:"dependencies"`
	ExternalRef  string   `json:"external_ref"`
}

// issueType is the issue's type, from either spelling bd uses for it.
func (b bdIssue) issueType() string {
	if b.IssueType != "" {
		return b.IssueType
	}
	return b.Type
}

// parent is the id of the issue's parent: its parent field, or the first
// parent-child dependency, whichever bd gave first.
func (b bdIssue) parent() string {
	if b.Parent != "" {
		return b.Parent
	}
	for _, d := range b.Dependencies {
		if on, kind := d.target(); kind == "parent-child" {
			return on
		}
	}
	return ""
}

// parseIssues reads a JSON array of issues or one issue object.
func parseIssues(out []byte) ([]bdIssue, error) {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil, errors.New("no output")
	}
	var issues []bdIssue
	if out[0] == '{' {
		var one bdIssue
		if err := json.Unmarshal(out, &one); err != nil {
			return nil, err
		}
		return append(issues, one), nil
	}
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, err
	}
	return issues, nil
}

// wire turns the issue into a tracker wire item, or says why it cannot.
func (b bdIssue) wire() (gungnir.TrackerWireItem, error) {
	w := gungnir.TrackerWireItem{
		Ref: b.ID, Key: b.ID, Title: b.Title, Body: b.Description, State: b.Status,
		Labels: b.Labels, Parent: b.Parent, Type: b.issueType(),
	}
	if b.Priority != nil {
		w.Priority = "P" + strconv.Itoa(*b.Priority)
	}
	for _, d := range b.Dependencies {
		switch on, kind := d.target(); kind {
		case "blocks":
			w.DependsOn = append(w.DependsOn, on)
		case "parent-child":
			if w.Parent == "" {
				w.Parent = on
			}
		}
	}
	if err := w.Check(); err != nil {
		return gungnir.TrackerWireItem{}, err
	}
	return w, nil
}
