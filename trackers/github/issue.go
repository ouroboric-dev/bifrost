// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ouroboric-dev/gungnir"
)

const needMappedStates = "bifrost-github needs mapped_states: use a ygg that sends them (B-575)"

var markerLine = regexp.MustCompile(`^<!-- ygg-add-id=[0-9a-f]* -->$`)

// addMarker is the marker line of an issue added with id.
func addMarker(id string) string { return "<!-- ygg-add-id=" + hex.EncodeToString([]byte(id)) + " -->" }

// commentMarker is the marker line of the comment written for id.
func commentMarker(id string) string {
	return "<!-- ygg-comment-id=" + hex.EncodeToString([]byte(id)) + " -->"
}

// lastLine returns the text after the last newline of a body.
func lastLine(body string) string {
	return body[strings.LastIndex(body, "\n")+1:]
}

// currentMarker returns the add marker on the last line of body, or the empty marker.
func currentMarker(body string) string {
	if l := lastLine(body); markerLine.MatchString(l) {
		return l
	}
	return addMarker("")
}

// withMarker writes text and marker as the adapter does: the marker alone when text is empty.
func withMarker(text, marker string) string {
	if text == "" {
		return marker
	}
	return text + "\n\n" + marker
}

// wireIssue is the part of a GitHub issue this adapter reads.
type wireIssue struct {
	Number      int             `json:"number"`
	NodeID      string          `json:"node_id"`
	Title       string          `json:"title"`
	Body        *string         `json:"body"`
	State       string          `json:"state"`
	StateReason string          `json:"state_reason"`
	HTMLURL     string          `json:"html_url"`
	RepoURL     string          `json:"repository_url"`
	PullRequest json.RawMessage `json:"pull_request"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// isStateLabel says whether a label name is a state label.
func isStateLabel(name string, mapped []string) bool { return stateLabel(name, mapped) != "" }

// stateLabel returns the mapped word that a label stands for, or "". GitHub has one label for every letter case of a
// name and keeps its first spelling, so the case does not count; the word is spelled as mapped spells it.
func stateLabel(name string, mapped []string) string {
	for _, w := range []string{"open", "closed:completed", "closed:not_planned"} {
		if strings.EqualFold(name, w) {
			return ""
		}
	}
	for _, m := range mapped {
		if strings.EqualFold(m, name) {
			return m
		}
	}
	return ""
}

// hasLabel says whether names holds the label name, in any letter case.
func hasLabel(names []string, name string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
}

// isPull says whether the issue is a pull request, which GitHub numbers and lists with the issues.
func (is wireIssue) isPull() bool {
	return len(is.PullRequest) > 0 && string(is.PullRequest) != "null"
}

// stateOf returns the state of an issue; two or more state labels on an open issue are an error.
func stateOf(is wireIssue, mapped []string) (string, error) {
	if is.State == "closed" {
		if is.StateReason == "not_planned" {
			return "closed:not_planned", nil
		}
		return "closed:completed", nil
	}
	var found []string
	for _, l := range is.Labels {
		if word := stateLabel(l.Name, mapped); word != "" {
			found = append(found, word)
		}
	}
	switch len(found) {
	case 0:
		return "open", nil
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("the issue has more than one state label: %s", strings.Join(found, ", "))
}

// stripMarker removes the adapter's marker from the last line of a body.
func stripMarker(body string) string {
	i := strings.LastIndex(body, "\n")
	if i < 0 {
		if markerLine.MatchString(body) {
			return ""
		}
		return body
	}
	if markerLine.MatchString(body[i+1:]) && strings.HasSuffix(body[:i], "\n") {
		return body[:i-1]
	}
	return body
}

// parseKey splits owner/repo#<number> and checks it against the scope.
func parseKey(key, scope string) (int, *gungnir.TrackerError) {
	bad := func(msg string) (int, *gungnir.TrackerError) {
		return 0, &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: msg}
	}
	path, num, ok := strings.Cut(key, "#")
	if !ok {
		return bad("key must be owner/repo#<number>")
	}
	if _, _, ok := splitScope(path); !ok {
		return bad("key must be owner/repo#<number>")
	}
	if num == "" || len(num) > 10 {
		return bad("key must end in a number of at most 10 digits")
	}
	for _, r := range num {
		if r < '0' || r > '9' {
			return bad("key must end in a number of at most 10 digits")
		}
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 1 {
		return bad("key must end in a positive number")
	}
	if !strings.EqualFold(path, scope) {
		return bad("key names a repository other than the scope")
	}
	return n, nil
}

func item(is wireIssue, key string, mapped []string) (*gungnir.TrackerWireItem, error) {
	state, err := stateOf(is, mapped)
	if err != nil {
		return nil, err
	}
	it := &gungnir.TrackerWireItem{Key: key, Ref: is.NodeID, Title: is.Title, State: state, URL: is.HTMLURL}
	if is.Body != nil {
		it.Body = stripMarker(*is.Body)
	}
	for _, l := range is.Labels {
		if !isStateLabel(l.Name, mapped) {
			it.Labels = append(it.Labels, l.Name)
		}
	}
	return it, nil
}

// fetchIssue reads issue n of the scope. GitHub redirects a transferred issue, so the answer must be the number asked
// for and, where it names its repository, one of the scope: the scope's own name, or the name it was renamed to.
func fetchIssue(c *client, repoPath, scope string, n int) (wireIssue, *gungnir.TrackerError) {
	var is wireIssue
	fail := func(kind gungnir.TrackerErrorKind, msg string) (wireIssue, *gungnir.TrackerError) {
		return wireIssue{}, &gungnir.TrackerError{Kind: kind, Message: msg}
	}
	body, bad := c.get(repoPath + "/issues/" + strconv.Itoa(n))
	if bad != nil {
		return wireIssue{}, bad
	}
	if err := json.Unmarshal(body, &is); err != nil {
		return fail(gungnir.TrackerErrorUnreachable, "GitHub answered an issue this adapter cannot read")
	}
	if is.isPull() {
		return fail(gungnir.TrackerErrorNotFound, "the key names a pull request, not an issue")
	}
	const elsewhere = "the issue is not in the repository any more"
	if is.Number != n {
		return fail(gungnir.TrackerErrorNotFound, elsewhere)
	}
	if is.RepoURL == "" || hasRepo(is.RepoURL, scope) {
		return is, nil
	}
	body, bad = c.get(repoPath)
	if bad != nil {
		return wireIssue{}, bad
	}
	var repo struct {
		FullName string `json:"full_name"`
	}
	if err := json.Unmarshal(body, &repo); err != nil || repo.FullName == "" || !hasRepo(is.RepoURL, repo.FullName) {
		return fail(gungnir.TrackerErrorNotFound, elsewhere)
	}
	return is, nil
}

// hasRepo says whether a repository URL ends in the repository name, owner/repo.
func hasRepo(repoURL, name string) bool {
	return strings.HasSuffix(strings.ToLower(repoURL), "/repos/"+strings.ToLower(name))
}

func get(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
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
	is, fail := fetchIssue(c, repoPath, req.Target.Scope, n)
	if fail != nil {
		ans.Error = fail
		return ans
	}
	it, err := item(is, req.Target.Scope+"#"+strconv.Itoa(n), req.MappedStates)
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorInvalid, err.Error())
	}
	ans.Item = it
	return ans
}

func list(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
	c, repoPath, bad := target(req, token)
	if bad != nil {
		ans.Error = bad
		return ans
	}
	pages, fail := c.getAll(repoPath + "/issues?state=all&per_page=100")
	if fail != nil {
		ans.Error = fail
		return ans
	}
	items, leftOut := []gungnir.TrackerWireItem{}, 0
	for _, body := range pages {
		var issues []wireIssue
		if err := json.Unmarshal(body, &issues); err != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered issues this adapter cannot read")
		}
		for _, is := range issues {
			if is.isPull() {
				continue
			}
			it, err := item(is, req.Target.Scope+"#"+strconv.Itoa(is.Number), req.MappedStates)
			if err != nil {
				leftOut++
				continue
			}
			if slices.Contains(req.States, it.State) {
				items = append(items, *it)
			}
		}
	}
	ans.Items, ans.LeftOut = items, leftOut // an error answer holds no left_out
	return ans
}
