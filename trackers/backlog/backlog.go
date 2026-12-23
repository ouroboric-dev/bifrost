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
	"slices"
	"strconv"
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
		case gungnir.TrackerOpAdd:
			return add(ans, req, path, f)
		case gungnir.TrackerOpUpdate:
			return update(ans, req, path, f)
		}
		return remove(ans, req, path, f)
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

// writeFile replaces path with data through a temporary file in the same folder; the old file stays whole on error.
func writeFile(path string, data []byte) (err error) {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".backlog.md.*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// checkBody returns why a body cannot be stored, or "".
func checkBody(body string) string {
	for _, l := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(l, "## "):
			return "the body holds a line that starts with ## "
		case strings.HasPrefix(l, "### "):
			return "the body holds a line that starts with ### "
		case hasPrefix(l, stagePrefixes):
			return "the body holds a Stage line"
		case hasPrefix(l, reportPrefixes):
			return "the body holds a Report line"
		case strings.Contains(l, "<!-- ygg-"):
			return "the body holds a line that holds <!-- ygg-"
		case l == bodyClose:
			return "the body holds the line " + bodyClose
		}
	}
	return ""
}

func hasPrefix(l string, prefixes []string) bool {
	_, ok := prefixed(l, prefixes)
	return ok
}

func key(n uint64) string { return fmt.Sprintf("B-%03d", n) }

// nextIDLine finds the "Next id: B-<digits>" line before the first item heading.
func nextIDLine(f *file) (line int, num uint64, ok bool) {
	end := len(f.lines)
	if len(f.items) > 0 {
		end = f.items[0].start
	}
	for i := 0; i < end; i++ {
		rest, found := strings.CutPrefix(f.lines[i], "Next id: B-")
		if !found {
			continue
		}
		n, err := strconv.ParseUint(rest, 10, 64)
		if err != nil {
			continue
		}
		return i, n, true
	}
	return 0, 0, false
}

func lineOffset(f *file, line int) int {
	pos := 0
	for i := 0; i < line && i < len(f.lines); i++ {
		pos += len(f.lines[i]) + 1
	}
	return min(pos, len(f.data))
}

func add(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, path string, f *file) gungnir.TrackerAnswer {
	invalid := func(msg string) gungnir.TrackerAnswer { return refuse(ans, gungnir.TrackerErrorInvalid, msg) }
	switch {
	case req.Title == "":
		return invalid("add needs a title")
	case req.State == "":
		return invalid("add needs a state")
	}
	if known := stageNames(); !contains(known, req.State) {
		ans = refuse(ans, gungnir.TrackerErrorUnknownState,
			fmt.Sprintf("state %q is not one of %s", req.State, strings.Join(known, ", ")))
		ans.Error.States = known
		return ans
	}
	if strings.ContainsAny(req.Title, "\r\n") {
		return invalid("the title holds a line break")
	}
	body := ""
	if req.Body != nil {
		body = *req.Body
	}
	if msg := checkBody(body); msg != "" {
		return invalid(msg)
	}
	if strings.ContainsAny(req.ID, "\r\n") || strings.Contains(req.ID, "--") {
		return invalid("the id holds a line break or --")
	}
	if req.ID != "" {
		mark := addIDMark + req.ID + " -->"
		for _, it := range f.items {
			for _, i := range it.addIDs {
				if f.lines[i] == mark {
					req.Key = it.key
					return get(ans, req, path, f)
				}
			}
		}
	}

	var highest uint64
	for _, it := range f.items {
		highest = max(highest, it.number)
	}
	nextLine, next, hasNext := nextIDLine(f)
	number := highest + 1
	if hasNext {
		if highest >= next {
			return invalid(fmt.Sprintf("Next id: %s is not above %s, the highest item", key(next), key(highest)))
		}
		number = next
	}
	newKey := key(number)

	var sb strings.Builder
	sb.WriteString("### " + newKey + ": " + req.Title + "\n\n- **Stage:** " + req.State + "\n")
	if req.ID != "" {
		sb.WriteString(addIDMark + req.ID + " -->\n")
	}
	sb.WriteString(bodyOpen + "\n" + body + "\n" + bodyClose + "\n\n")
	ins := sb.String()

	at := len(f.data)
	for i, l := range f.lines {
		if l != "## Open" {
			continue
		}
		for j := i + 1; j < len(f.lines); j++ {
			if strings.HasPrefix(f.lines[j], "## ") {
				at = lineOffset(f, j)
				break
			}
		}
		break
	}
	if at == len(f.data) && at > 0 && f.data[at-1] != '\n' {
		ins = "\n" + ins
	}
	// Both edits are placed by offsets in the original file; the later one goes first.
	nextAt, nextEnd, nextText := 0, 0, ""
	if hasNext {
		nextAt = lineOffset(f, nextLine)
		nextEnd = nextAt + len(f.lines[nextLine])
		nextText = "Next id: " + key(number+1)
	} else {
		nextAt, nextText = nextIDInsert(f, number+1)
		nextEnd = nextAt
	}
	var out string
	if nextAt > at {
		out = string(f.data[:at]) + ins + string(f.data[at:nextAt]) + nextText + string(f.data[nextEnd:])
	} else {
		out = string(f.data[:nextAt]) + nextText + string(f.data[nextEnd:at]) + ins + string(f.data[at:])
	}
	if err := writeFile(path, []byte(out)); err != nil {
		return invalid(fmt.Sprintf("%s cannot be written: %v", path, err))
	}
	req.Key = newKey
	return get(ans, req, path, parse([]byte(out)))
}

// nextIDInsert gives the offset and the text that add the Next id line after the first "# " line
// outside the front matter, or after the front matter, or first.
func nextIDInsert(f *file, number uint64) (int, string) {
	line := "Next id: " + key(number) + "\n"
	start := 0
	if len(f.lines) > 0 && f.lines[0] == "---" {
		for i := 1; i < len(f.lines); i++ {
			if f.lines[i] == "---" {
				start = i + 1
				break
			}
		}
	}
	for i := start; i < len(f.lines); i++ {
		if !strings.HasPrefix(f.lines[i], "# ") {
			continue
		}
		ins := "\n" + line
		if i+1 < len(f.lines) && f.lines[i+1] != "" {
			ins += "\n"
		}
		return lineOffset(f, i+1), ins
	}
	return lineOffset(f, start), line
}

var lineBreaks = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func unknownState(ans gungnir.TrackerAnswer, state string) gungnir.TrackerAnswer {
	known := stageNames()
	ans = refuse(ans, gungnir.TrackerErrorUnknownState,
		fmt.Sprintf("state %q is not one of %s", state, strings.Join(known, ", ")))
	ans.Error.States = known
	return ans
}

func update(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, path string, f *file) gungnir.TrackerAnswer {
	invalid := func(msg string) gungnir.TrackerAnswer { return refuse(ans, gungnir.TrackerErrorInvalid, msg) }
	if req.Key == "" {
		return invalid("update needs a key")
	}
	var it *item
	for _, c := range f.items {
		if c.key == req.Key {
			it = c
			break
		}
	}
	if it == nil {
		return refuse(ans, gungnir.TrackerErrorNotFound, req.Key+" is not in "+path)
	}
	current, reason := it.usable()
	if reason != "" {
		return invalid(reason)
	}
	known := stageNames()
	for _, s := range []string{req.State, req.Expected} {
		if s != "" && !contains(known, s) {
			return unknownState(ans, s)
		}
	}
	if strings.ContainsAny(req.Title, "\r\n") {
		return invalid("the title holds a line break")
	}
	if req.Body != nil {
		if msg := checkBody(*req.Body); msg != "" {
			return invalid(msg)
		}
	}
	if strings.ContainsAny(req.ID, "\r\n") || strings.Contains(req.ID, "--") {
		return invalid("the id holds a line break or --")
	}
	if req.Expected != "" && req.Expected != current {
		ans = refuse(ans, gungnir.TrackerErrorMoved, fmt.Sprintf("%s is in %s, not %s", it.key, current, req.Expected))
		ans.Error.State = current
		return ans
	}

	heading := f.lines[it.start]
	if req.Title != "" {
		heading = "### " + it.key + ": " + req.Title
	}
	sec := slices.Clone(f.lines[it.start+1 : it.end])
	stage := it.stages[0] - it.start - 1
	if req.State != "" {
		sec[stage] = "- **Stage:** " + req.State
	}
	if req.Body != nil {
		sec = setBody(sec, it, stage, *req.Body)
	}
	if req.Comment != "" {
		sec = setComment(sec, lineBreaks.Replace(req.Comment), req.ID)
	}
	lines := slices.Concat(f.lines[:it.start], []string{heading}, sec, f.lines[it.end:])
	out := strings.Join(lines, "\n")
	if out == string(f.data) {
		return ans
	}
	if err := writeFile(path, []byte(out)); err != nil {
		return invalid(fmt.Sprintf("%s cannot be written: %v", path, err))
	}
	return ans
}

// setBody puts body into the section sec (the lines after the heading); stage is the index of its Stage line.
func setBody(sec []string, it *item, stage int, body string) []string {
	block := strings.Split(body, "\n")
	open := slices.Index(sec, bodyOpen)
	if open >= 0 {
		if end := slices.Index(sec[open+1:], bodyClose); end >= 0 {
			return slices.Concat(sec[:open+1], block, sec[open+1+end:])
		}
	}
	skip := map[int]bool{}
	for _, set := range [][]int{it.stages, it.report, it.addIDs} {
		for _, i := range set {
			skip[i-it.start-1] = true
		}
	}
	last := len(sec) - 1
	for last >= 0 && blank(sec[last]) {
		last--
	}
	real := false
	for i := 0; i <= last; i++ {
		real = real || (!skip[i] && !blank(sec[i]))
	}
	full := slices.Concat([]string{bodyOpen}, block, []string{bodyClose})
	if !real {
		// no body line: the block follows the Stage line
		return slices.Concat(sec[:stage+1], full, sec[stage+1:])
	}
	var out []string
	placed := false
	for i := 0; i <= last; i++ {
		if skip[i] {
			out = append(out, sec[i])
		} else if !placed {
			out = append(out, full...)
			placed = true
		}
	}
	return append(out, sec[last+1:]...)
}

// setComment replaces the Report line of the comment id, or adds the line after the last non-empty line.
func setComment(sec []string, comment, id string) []string {
	line := "- **Report:** " + comment
	if id != "" {
		mark := " " + commentIDMark + id + " -->"
		line += mark
		for i, l := range sec {
			if text, ok := prefixed(l, reportPrefixes); ok && strings.HasSuffix(text, mark) {
				sec[i] = line
				return sec
			}
		}
	}
	last := len(sec) - 1
	for last >= 0 && blank(sec[last]) {
		last--
	}
	return slices.Concat(sec[:last+1], []string{line}, sec[last+1:])
}

// remove deletes the whole section of an item; the Next id line stays as it is.
func remove(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, path string, f *file) gungnir.TrackerAnswer {
	if req.Key == "" {
		return refuse(ans, gungnir.TrackerErrorInvalid, "delete needs a key")
	}
	for _, it := range f.items {
		if it.key != req.Key {
			continue
		}
		out := strings.Join(slices.Concat(f.lines[:it.start], f.lines[it.end:]), "\n")
		if err := writeFile(path, []byte(out)); err != nil {
			return refuse(ans, gungnir.TrackerErrorInvalid, fmt.Sprintf("%s cannot be written: %v", path, err))
		}
		return ans
	}
	return refuse(ans, gungnir.TrackerErrorNotFound, req.Key+" is not in "+path)
}
