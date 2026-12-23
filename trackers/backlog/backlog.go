// SPDX-License-Identifier: AGPL-3.0-only

// Package backlog answers the tracker adapter protocol for Backlog.md.
package backlog

import (
	"encoding/json"
	"fmt"

	"github.com/ouroboric-dev/gungnir"
)

// Handle answers one request.
func Handle(req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	ans := gungnir.TrackerAnswer{Version: gungnir.TrackerProtocolVersion, Op: req.Op}
	if req.Version != gungnir.TrackerProtocolVersion {
		return refuse(ans, gungnir.TrackerErrorInvalid,
			fmt.Sprintf("version %d is not supported; this adapter speaks version 1", req.Version))
	}
	switch req.Op {
	case gungnir.TrackerOpDescribe:
		ans.Versions = []int{gungnir.TrackerProtocolVersion}
		ans.Tracker = "backlog.md"
		ans.Fields = []string{}
		ans.Can = &gungnir.TrackerCan{Comment: true, Edit: true, State: true, Add: true, Delete: true}
		ans.Public = "unknown"
		return ans
	case gungnir.TrackerOpGet, gungnir.TrackerOpList, gungnir.TrackerOpAdd, gungnir.TrackerOpUpdate, gungnir.TrackerOpDelete:
		return refuse(ans, gungnir.TrackerErrorUnsupported, string(req.Op)+" is not built yet")
	}
	return refuse(ans, gungnir.TrackerErrorInvalid,
		fmt.Sprintf("op %q is not one of describe, get, list, add, update, delete", string(req.Op)))
}

func refuse(ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind, msg string) gungnir.TrackerAnswer {
	ans.Error = &gungnir.TrackerError{Kind: kind, Message: msg}
	return ans
}

// Encode marshals an answer; a describe answer keeps its empty fields as [].
func Encode(ans gungnir.TrackerAnswer) ([]byte, error) {
	data, err := json.Marshal(ans)
	if err != nil || ans.Op != gungnir.TrackerOpDescribe || ans.Error != nil {
		return data, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	m["fields"] = json.RawMessage("[]")
	return json.Marshal(m)
}
