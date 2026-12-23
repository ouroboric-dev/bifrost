// SPDX-License-Identifier: AGPL-3.0-only

// Package backlog answers the tracker adapter protocol for Backlog.md.
package backlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
		path, f, bad := openFile(req)
		if bad != nil {
			return refuse(ans, gungnir.TrackerErrorInvalid, *bad)
		}
		switch req.Op {
		case gungnir.TrackerOpGet:
			return get(ans, req, path, f)
		case gungnir.TrackerOpList:
			return list(ans, req, f)
		}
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

const maxFile = 64 << 20

// openFile reads <target.scope>/backlog.md; bad holds the message of an invalid answer.
func openFile(req gungnir.TrackerRequest) (path string, f *file, bad *string) {
	fail := func(msg string) (string, *file, *string) { return path, nil, &msg }
	if req.Target == nil || req.Target.Scope == "" {
		return fail("the request has no target.scope")
	}
	path = filepath.Join(req.Target.Scope, "backlog.md")
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fail(path + " does not exist")
	case err != nil:
		return fail(fmt.Sprintf("%s cannot be read: %v", path, err))
	case info.IsDir():
		return fail(path + " is not a file")
	case info.Size() > maxFile:
		return fail(path + " is larger than 64 MiB")
	}
	data, err := os.ReadFile(path) //nolint:gosec // the path is the backlog.md of the requested scope, by design
	if err != nil {
		return fail(fmt.Sprintf("%s cannot be read: %v", path, err))
	}
	if len(data) > maxFile {
		return fail(path + " is larger than 64 MiB")
	}
	return path, parse(data), nil
}

func stageNames() []string {
	var names []string
	for _, s := range gungnir.AllTrackerStages() {
		names = append(names, string(s))
	}
	return names
}

// usable returns the state of an item, or the reason it has none.
func (it *item) usable() (state, reason string) {
	switch len(it.words) {
	case 0:
		return "", it.key + " has no Stage: line"
	case 1:
	default:
		return "", fmt.Sprintf("%s has %d Stage: lines", it.key, len(it.words))
	}
	for _, n := range stageNames() {
		if n == it.words[0] {
			return n, ""
		}
	}
	return "", fmt.Sprintf("%s has Stage: %s, not one of %s", it.key, it.words[0], strings.Join(stageNames(), ", "))
}

func (it *item) wire(state string) gungnir.TrackerWireItem {
	return gungnir.TrackerWireItem{Ref: it.key, Key: it.key, Title: it.title, Body: it.body, State: state}
}

func get(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, path string, f *file) gungnir.TrackerAnswer {
	if req.Key == "" {
		return refuse(ans, gungnir.TrackerErrorInvalid, "get needs a key")
	}
	for _, it := range f.items {
		if it.key != req.Key {
			continue
		}
		state, reason := it.usable()
		if reason != "" {
			return refuse(ans, gungnir.TrackerErrorInvalid, reason)
		}
		w := it.wire(state)
		ans.Item = &w
		return ans
	}
	return refuse(ans, gungnir.TrackerErrorNotFound, req.Key+" is not in "+path)
}

func list(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, f *file) gungnir.TrackerAnswer {
	known := stageNames()
	want := map[string]bool{}
	for _, s := range req.States {
		if !contains(known, s) {
			ans = refuse(ans, gungnir.TrackerErrorUnknownState, fmt.Sprintf("state %q is not one of %s", s, strings.Join(known, ", ")))
			ans.Error.States = known
			return ans
		}
		want[s] = true
	}
	ans.Items = []gungnir.TrackerWireItem{}
	for _, it := range f.items {
		state, reason := it.usable()
		switch {
		case reason != "":
			ans.LeftOut++
		case len(want) == 0 || want[state]:
			ans.Items = append(ans.Items, it.wire(state))
		}
	}
	return ans
}

func contains(list []string, s string) bool {
	for _, l := range list {
		if l == s {
			return true
		}
	}
	return false
}
