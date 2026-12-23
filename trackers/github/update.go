// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/ouroboric-dev/gungnir"
)

// stateWords lists the states an update can ask for: open, the two closed states, then the label words of mapped.
func stateWords(mapped []string) []string {
	words := []string{"open", "closed:completed", "closed:not_planned"}
	for _, m := range mapped {
		if isStateLabel(m, mapped) && !slices.Contains(words, m) {
			words = append(words, m)
		}
	}
	return words
}

// sameSet says whether two label lists hold the same names.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

func update(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
	c, repoPath, bad := target(req, token)
	if bad != nil {
		ans.Error = bad
		return ans
	}
	n, bad := parseKey(req.Key, req.Target.Scope)
	if bad != nil {
		ans.Error = bad
		return ans
	}
	if req.Title != "" || req.Body != nil || req.Comment != "" {
		return refuse(ans, gungnir.TrackerErrorUnsupported, "update of title, body and comment is not built yet")
	}
	if req.State == "" {
		return ans
	}
	words := stateWords(req.MappedStates)
	if !slices.Contains(words, req.State) {
		ans.Error = &gungnir.TrackerError{
			Kind:    gungnir.TrackerErrorUnknownState,
			Message: fmt.Sprintf("the state %s is not one of the mapped states", req.State),
			States:  words,
		}
		return ans
	}
	path := repoPath + "/issues/" + strconv.Itoa(n)
	body, fail := c.get(path)
	if fail != nil {
		ans.Error = fail
		return ans
	}
	var is wireIssue
	if err := json.Unmarshal(body, &is); err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered an issue this adapter cannot read")
	}
	if len(is.PullRequest) > 0 && string(is.PullRequest) != "null" {
		return refuse(ans, gungnir.TrackerErrorNotFound, "the key names a pull request, not an issue")
	}
	if req.Expected != "" {
		cur, err := stateOf(is, req.MappedStates)
		if err != nil {
			return refuse(ans, gungnir.TrackerErrorInvalid, err.Error())
		}
		if cur != req.Expected {
			ans.Error = &gungnir.TrackerError{
				Kind:    gungnir.TrackerErrorMoved,
				Message: "the item is in state " + cur + ", not " + req.Expected,
				State:   cur,
			}
			return ans
		}
	}

	var have, keep []string
	for _, l := range is.Labels {
		have = append(have, l.Name)
		if !isStateLabel(l.Name, req.MappedStates) {
			keep = append(keep, l.Name)
		}
	}
	patch := map[string]any{}
	labels := keep
	switch req.State {
	case "open":
	case "closed:completed", "closed:not_planned":
		patch["state"] = "closed"
		patch["state_reason"] = req.State[len("closed:"):]
	default:
		labels = append(slices.Clone(keep), req.State)
	}
	if req.State != "closed:completed" && req.State != "closed:not_planned" && is.State == "closed" {
		patch["state"] = "open"
	}
	if !sameSet(labels, have) {
		if labels == nil {
			labels = []string{}
		}
		patch["labels"] = labels
	}
	if len(patch) == 0 {
		return ans
	}
	if _, fail := c.patch(path, patch); fail != nil {
		ans.Error = fail
	}
	return ans
}
