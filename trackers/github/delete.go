// SPDX-License-Identifier: AGPL-3.0-only

package github

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ouroboric-dev/gungnir"
)

const deleteMutation = `mutation($id:ID!){deleteIssue(input:{issueId:$id}){clientMutationId}}`

// graphQLURL is the GraphQL address on the host of an API base.
func graphQLURL(base string) string {
	if root, ok := strings.CutSuffix(base, "/api/v3"); ok {
		return root + "/api/graphql"
	}
	return base + "/graphql"
}

func deleteIssue(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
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
	body, fail := c.get(repoPath)
	if fail != nil {
		ans.Error = fail
		return ans
	}
	var repo struct {
		Permissions struct {
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(body, &repo); err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered a repository this adapter cannot read")
	}
	if !repo.Permissions.Admin {
		return refuse(ans, gungnir.TrackerErrorUnsupported, "deleting an issue needs a token with admin rights on the repository")
	}
	body, fail = c.get(repoPath + "/issues/" + strconv.Itoa(n))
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
	if is.NodeID == "" {
		return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered an issue without a node_id")
	}
	body, _, fail = c.send("POST", graphQLURL(c.base), mustJSON(map[string]any{
		"query": deleteMutation, "variables": map[string]any{"id": is.NodeID},
	}))
	if fail != nil {
		ans.Error = fail
		return ans
	}
	var out struct {
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered a GraphQL reply this adapter cannot read")
	}
	if len(out.Errors) == 0 {
		return ans
	}
	kind := gungnir.TrackerErrorInvalid
	for _, e := range out.Errors {
		if e.Type == "FORBIDDEN" {
			kind = gungnir.TrackerErrorUnsupported
		}
	}
	msg := "GitHub refused to delete the issue"
	if m := out.Errors[0].Message; m != "" {
		msg += ": " + c.clean(m)
	}
	return refuse(ans, kind, msg)
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}
