// SPDX-License-Identifier: AGPL-3.0-only

// Package beads answers the tracker adapter protocol for beads.
package beads

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ouroboric-dev/gungnir"
)

// Handle answers one request.
func Handle(req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	ans := gungnir.TrackerAnswer{Version: gungnir.TrackerProtocolVersion, Op: req.Op}
	if req.Version != gungnir.TrackerProtocolVersion {
		return refuse(ans, gungnir.TrackerErrorInvalid,
			fmt.Sprintf("the request has version %d; this adapter speaks version 1", req.Version))
	}
	switch req.Op {
	case gungnir.TrackerOpDescribe:
		ans.Versions = []int{gungnir.TrackerProtocolVersion}
		ans.Tracker = "beads"
		ans.Public = "unknown"
		ans.Can = &gungnir.TrackerCan{Comment: true, Edit: true, State: true, Add: true, Delete: true}
		ans.Fields = []string{"parent", "depends_on", "priority", "labels"}
		return ans
	case gungnir.TrackerOpGet, gungnir.TrackerOpList, gungnir.TrackerOpAdd, gungnir.TrackerOpUpdate, gungnir.TrackerOpDelete:
		if req.Target == nil || req.Target.Scope == "" {
			return refuse(ans, gungnir.TrackerErrorInvalid, "the request has no target.scope")
		}
		if req.Op == gungnir.TrackerOpGet {
			return get(ans, req)
		}
		if req.Op == gungnir.TrackerOpList {
			return list(ans, req)
		}
		return refuse(ans, gungnir.TrackerErrorUnsupported, string(req.Op)+" is not built yet")
	}
	return refuse(ans, gungnir.TrackerErrorInvalid, fmt.Sprintf("the op %s is not known", string(req.Op)))
}

func refuse(ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind, msg string) gungnir.TrackerAnswer {
	ans.Error = &gungnir.TrackerError{Kind: kind, Message: msg}
	return ans
}

// Encode marshals an answer.
func Encode(ans gungnir.TrackerAnswer) ([]byte, error) {
	return json.Marshal(ans)
}

func get(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	const unreadable = "bd show answered output this adapter cannot read"
	out, fail := runBD(req.Target.Scope, "--json", "show", req.Key)
	if fail != nil {
		return refuse(ans, classify(fail, true), fail.msg)
	}
	issues, err := parseIssues(out)
	if err != nil || len(issues) != 1 || issues[0].ID != req.Key {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadable)
	}
	item, err := issues[0].wire()
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadable)
	}
	ans.Item = &item
	return ans
}

const unreadableList = "bd list answered output this adapter cannot read"

func list(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	out, fail := runBD(req.Target.Scope, "--json", "list", "--all", "--limit", "0")
	if fail != nil {
		return refuse(ans, classify(fail, false), fail.msg)
	}
	issues, err := parseIssues(out)
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableList)
	}
	items := []gungnir.TrackerWireItem{}
	for _, is := range issues {
		item, err := is.wire()
		if err != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableList)
		}
		if len(req.States) == 0 || slices.Contains(req.States, is.Status) {
			items = append(items, item)
		}
	}
	ans.Items = items
	return ans
}
