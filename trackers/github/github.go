// SPDX-License-Identifier: AGPL-3.0-only

// Package github answers the tracker adapter protocol for GitHub issues.
package github

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/ouroboric-dev/gungnir"
)

const defaultBase = "https://api.github.com"

// Handle answers one request. The token is the credential for GitHub; it is never written into an answer.
func Handle(req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
	ans := gungnir.TrackerAnswer{Version: gungnir.TrackerProtocolVersion, Op: req.Op}
	if req.Version != gungnir.TrackerProtocolVersion {
		return refuse(ans, gungnir.TrackerErrorInvalid,
			fmt.Sprintf("the request has version %d; this adapter speaks version 1", req.Version))
	}
	switch req.Op {
	case gungnir.TrackerOpDescribe:
		return describe(ans, req, token)
	}
	if req.Op != gungnir.TrackerOpDescribe && len(req.MappedStates) == 0 {
		return refuse(ans, gungnir.TrackerErrorInvalid, needMappedStates)
	}
	switch req.Op {
	case gungnir.TrackerOpGet:
		return get(ans, req, token)
	case gungnir.TrackerOpList:
		return list(ans, req, token)
	case gungnir.TrackerOpUpdate:
		return update(ans, req, token)
	case gungnir.TrackerOpAdd:
		return add(ans, req, token)
	case gungnir.TrackerOpDelete:
		return deleteIssue(ans, req, token)
	}
	return refuse(ans, gungnir.TrackerErrorInvalid, fmt.Sprintf("the op %s is not known", string(req.Op)))
}

// Encode marshals an answer.
func Encode(ans gungnir.TrackerAnswer) ([]byte, error) {
	return json.Marshal(ans)
}

func refuse(ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind, msg string) gungnir.TrackerAnswer {
	ans.Error = &gungnir.TrackerError{Kind: kind, Message: msg}
	return ans
}

// target checks the request's target and returns the client and the repository path.
func target(req gungnir.TrackerRequest, token string) (*client, string, *gungnir.TrackerError) {
	var scope, rawURL string
	if req.Target != nil {
		scope, rawURL = req.Target.Scope, req.Target.URL
	}
	owner, repo, ok := splitScope(scope)
	if !ok {
		return nil, "", &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: "scope must be owner/repo"}
	}
	base, err := baseURL(rawURL)
	if err != nil {
		return nil, "", &gungnir.TrackerError{Kind: gungnir.TrackerErrorInvalid, Message: err.Error()}
	}
	return newClient(base, token), "/repos/" + owner + "/" + repo, nil
}

func splitScope(scope string) (owner, repo string, ok bool) {
	owner, repo, found := strings.Cut(scope, "/")
	if !found || !namePart(owner) || !namePart(repo) {
		return "", "", false
	}
	return owner, repo, true
}

func namePart(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// baseURL checks target.url and drops a trailing slash; empty is the public API.
func baseURL(raw string) (string, error) {
	if raw == "" {
		return defaultBase, nil
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil, u.Scheme != "http" && u.Scheme != "https", u.Host == "", u.Hostname() == "":
		return "", fmt.Errorf("target.url must be an absolute http or https URL with a host")
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return "", fmt.Errorf("target.url must be https: plain http would send the token unencrypted")
	case u.User != nil:
		return "", fmt.Errorf("target.url must have no user info")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#"):
		return "", fmt.Errorf("target.url must have no query and no fragment")
	}
	return strings.TrimSuffix(raw, "/"), nil
}

// loopback says whether a host name is this machine's.
func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func describe(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, token string) gungnir.TrackerAnswer {
	c, repoPath, bad := target(req, token)
	if bad != nil {
		ans.Error = bad
		return ans
	}
	body, fail := c.get(repoPath)
	if fail != nil {
		ans.Error = fail
		return ans
	}
	var repo map[string]json.RawMessage
	if err := json.Unmarshal(body, &repo); err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, "GitHub answered a repository this adapter cannot read")
	}
	ans.Public = "unknown"
	if raw, ok := repo["private"]; ok {
		var private bool
		if json.Unmarshal(raw, &private) == nil {
			ans.Public = map[bool]string{true: "no", false: "yes"}[private]
		}
	}
	ans.Versions = []int{gungnir.TrackerProtocolVersion}
	ans.Tracker = "github"
	ans.Fields = []string{"url", "labels"}
	ans.Can = &gungnir.TrackerCan{Comment: true, Edit: true, State: true, Add: true, Delete: true}
	return ans
}
