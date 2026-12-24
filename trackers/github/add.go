// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/ouroboric-dev/gungnir"
)

func add(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
	c, repoPath, bad := target(req, token)
	if bad != nil {
		ans.Error = bad
		return ans
	}
	if req.ID == "" || req.Title == "" {
		return refuse(ans, gungnir.TrackerErrorInvalid, "add needs an id and a title")
	}
	if req.Parent != "" || len(req.DependsOn) > 0 {
		return refuse(ans, gungnir.TrackerErrorUnsupported, "bifrost-github does not set parent or depends_on")
	}
	for _, l := range req.Labels {
		if hasLabel(req.MappedStates, l) {
			return refuse(ans, gungnir.TrackerErrorInvalid, fmt.Sprintf("the label %s is a state word; set it as the state", l))
		}
	}
	state := req.State
	if state == "" {
		state = "open"
	}
	words := stateWords(req.MappedStates)
	if !slices.Contains(words, state) {
		ans.Error = &gungnir.TrackerError{
			Kind:    gungnir.TrackerErrorUnknownState,
			Message: fmt.Sprintf("the state %s is not one of the mapped states", state),
			States:  words,
		}
		return ans
	}

	marker := addMarker(req.ID)
	pages, fail := c.getAll(repoPath + "/issues?state=all&per_page=100")
	if fail != nil {
		ans.Error = fail
		return ans
	}
	newest := 0
	for _, page := range pages {
		var issues []wireIssue
		if err := json.Unmarshal(page, &issues); err != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered issues this adapter cannot read")
		}
		for _, is := range issues {
			newest = max(newest, is.Number)
			if is.addedWith(marker) {
				return repeated(ans, req, c, repoPath, is, state)
			}
		}
	}
	late, fail := addedSince(c, repoPath, req.Target.Scope, marker, newest)
	if fail != nil {
		ans.Error = fail
		return ans
	}
	if late != nil {
		return repeated(ans, req, c, repoPath, *late, state)
	}

	text := ""
	if req.Body != nil {
		text = *req.Body
	}
	labels := slices.Clone(req.Labels)
	if labels == nil {
		labels = []string{}
	}
	if isStateLabel(state, req.MappedStates) {
		labels = append(labels, state)
	}
	created, fail := c.post(repoPath+"/issues", map[string]any{
		"title": req.Title, "body": withMarker(text, marker), "labels": labels,
	})
	if fail != nil {
		ans.Error = fail
		return ans
	}
	var is wireIssue
	if err := json.Unmarshal(created, &is); err != nil || is.Number < 1 {
		return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered an issue this adapter cannot read")
	}
	if state == "closed:completed" || state == "closed:not_planned" {
		if fail := closeAs(c, repoPath, &is, state); fail != nil {
			ans.Error = fail
			return ans
		}
	}
	return answerItem(ans, is, req)
}

// addedWith says whether this is the issue that an add with the marker opened.
func (is wireIssue) addedWith(marker string) bool {
	return !is.isPull() && is.Body != nil && lastLine(*is.Body) == marker
}

// repeated answers the issue that an earlier add with the same id opened. An add that opened the issue and then failed
// to close it is finished here.
func repeated(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, c *client, repoPath string, is wireIssue, state string) gungnir.TrackerAnswer {
	if state != "open" && !isStateLabel(state, req.MappedStates) {
		if cur, err := stateOf(is, req.MappedStates); err == nil && cur == "open" {
			if fail := closeAs(c, repoPath, &is, state); fail != nil {
				ans.Error = fail
				return ans
			}
		}
	}
	return answerItem(ans, is, req)
}

const (
	maxGap   = 3   // numbers in a row that GitHub never gave, after which addedSince stops
	maxSince = 100 // the most numbers addedSince asks for
)

// addedSince looks for the issue with the marker among the numbers after newest, the highest of GitHub's list. The
// list leaves out for a moment what was just opened, and a retry comes within that moment; asked for by its number,
// the issue is there. It returns nil when there is none.
func addedSince(c *client, repoPath, scope, marker string, newest int) (*wireIssue, *gungnir.TrackerError) {
	gap := 0
	for n := newest + 1; gap < maxGap && n <= newest+maxSince; n++ {
		body, fail := c.get(repoPath + "/issues/" + strconv.Itoa(n))
		if c.status == http.StatusGone { // deleted since: the number was given, so a later one may be too
			gap = 0
			continue
		}
		if fail != nil && fail.Kind == gungnir.TrackerErrorNotFound {
			gap++
			continue
		}
		if fail != nil {
			return nil, fail
		}
		gap = 0
		var is wireIssue
		if err := json.Unmarshal(body, &is); err != nil {
			return nil, &gungnir.TrackerError{Kind: gungnir.TrackerErrorUnreachable, Message: "GitHub answered an issue this adapter cannot read"}
		}
		if !is.addedWith(marker) {
			continue
		}
		// Read again with the checks of a get: an issue that was moved to another repository is not this one's.
		is, fail = fetchIssue(c, repoPath, scope, n)
		if fail != nil && fail.Kind == gungnir.TrackerErrorNotFound {
			continue
		}
		if fail != nil {
			return nil, fail
		}
		return &is, nil
	}
	return nil, nil
}

// closeAs closes the issue with the reason of state, a closed:* word.
func closeAs(c *client, repoPath string, is *wireIssue, state string) *gungnir.TrackerError {
	reason := state[len("closed:"):]
	patch := map[string]any{"state": "closed", "state_reason": reason}
	if _, fail := c.patch(repoPath+"/issues/"+strconv.Itoa(is.Number), patch); fail != nil {
		return fail
	}
	is.State, is.StateReason = "closed", reason
	return nil
}

// answerItem answers an issue as get does.
func answerItem(ans gungnir.TrackerAnswer, is wireIssue, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	it, err := item(is, req.Target.Scope+"#"+strconv.Itoa(is.Number), req.MappedStates)
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorInvalid, err.Error())
	}
	ans.Item = it
	return ans
}
