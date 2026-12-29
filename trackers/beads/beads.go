// SPDX-License-Identifier: AGPL-3.0-only

// Package beads answers the tracker adapter protocol for beads.
package beads

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ouroboric-dev/gungnir"
)

// Handle answers one request.
func Handle(req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	ans := gungnir.TrackerAnswer{Version: gungnir.TrackerProtocolVersion, Op: req.Op}
	if req.Version != gungnir.TrackerProtocolVersion && req.Version != gungnir.TrackerProtocolVersionSettings {
		return refuse(ans, gungnir.TrackerErrorInvalid,
			fmt.Sprintf("the request has version %d; this adapter speaks versions 1 and 2", req.Version))
	}
	// An answer is of its request's version, but for describe, which is version 1 alone.
	if req.Op != gungnir.TrackerOpDescribe {
		ans.Version = req.Version
	}
	switch req.Op {
	case gungnir.TrackerOpDescribe:
		ans.Versions = []int{gungnir.TrackerProtocolVersion, gungnir.TrackerProtocolVersionSettings}
		ans.Tracker = "beads"
		ans.Public = "unknown"
		ans.Can = &gungnir.TrackerCan{Comment: true, Edit: true, State: true, Add: true, Delete: true}
		ans.Fields = []string{"parent", "depends_on", "blocked_by", "priority", "labels", "type"}
		return ans
	case gungnir.TrackerOpGet, gungnir.TrackerOpList, gungnir.TrackerOpAdd, gungnir.TrackerOpUpdate, gungnir.TrackerOpDelete:
		if req.Target == nil || req.Target.Scope == "" {
			return refuse(ans, gungnir.TrackerErrorInvalid, "the request has no target.scope")
		}
		var s settings
		// A request of version 1 has no settings, and behaves as it did before there were any.
		if req.Version == gungnir.TrackerProtocolVersionSettings {
			parsed, err := parseSettings(req.Target.Scope, req.Target.Settings)
			if err != nil {
				return refuse(ans, gungnir.TrackerErrorInvalid, oneLine(err.Error()))
			}
			s = parsed
		}
		return newRunner(req.Target.Scope, s).operate(ans, req)
	}
	return refuse(ans, gungnir.TrackerErrorInvalid, fmt.Sprintf("the op %s is not known", string(req.Op)))
}

// operate answers a request whose op is one of an item, in the way that the runner's settings name.
func (r *runner) operate(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	return r.say(r.one(ans, req))
}

// one does the operation itself.
func (r *runner) one(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest) gungnir.TrackerAnswer {
	switch req.Op {
	case gungnir.TrackerOpGet:
		return r.reading(ans, req, get)
	case gungnir.TrackerOpList:
		return r.reading(ans, req, list)
	case gungnir.TrackerOpAdd:
		return r.told(add(ans, req, r))
	case gungnir.TrackerOpUpdate:
		return r.told(update(ans, req, r))
	}
	return r.told(remove(ans, req, r))
}

// reading answers a get or a list, with a sync before it where the entry syncs and the copy wants one.
func (r *runner) reading(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest,
	do func(gungnir.TrackerAnswer, gungnir.TrackerRequest, *runner) gungnir.TrackerAnswer,
) gungnir.TrackerAnswer {
	if !r.s.sync {
		return do(ans, req, r)
	}
	stale, asOf := r.beforeRead()
	ans = do(ans, req, r)
	if ans.Error == nil {
		ans.Stale, ans.AsOf = stale, asOf
	}
	return ans
}

func refuse(ans gungnir.TrackerAnswer, kind gungnir.TrackerErrorKind, msg string) gungnir.TrackerAnswer {
	ans.Error = &gungnir.TrackerError{Kind: kind, Message: msg}
	return ans
}

// told says in an error that the request had changed the database before it: whoever does it again would else do it
// twice. An add has a new id each time a person types it, so it would make a second item.
func (r *runner) told(ans gungnir.TrackerAnswer) gungnir.TrackerAnswer {
	if ans.Error == nil || !r.changed {
		return ans
	}
	failed := *ans.Error
	failed.Message = strings.Replace(failed.Message, "; a change may have been made", "", 1) + "; a change was made"
	if ans.Op == gungnir.TrackerOpAdd {
		failed.Message += "; look with list before you try again"
	}
	ans.Error = &failed
	return ans
}

// Encode marshals an answer.
func Encode(ans gungnir.TrackerAnswer) ([]byte, error) {
	return json.Marshal(ans)
}

func get(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, r *runner) gungnir.TrackerAnswer {
	is, failed := find(r, req.Key)
	if failed != nil {
		return refuse(ans, failed.Kind, failed.Message)
	}
	item, err := is.wire()
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableShow)
	}
	// BlockedBy is a get-only answer: list stays one cheap call, and only a
	// get needs to know whether the item may be started on. A blocker fetch
	// that fails refuses the get rather than dropping a blocker silently.
	blocked, failed := openBlockers(r, is)
	if failed != nil {
		return refuse(ans, failed.Kind, failed.Message)
	}
	item.BlockedBy = blocked
	if err := item.Check(); err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableShow)
	}
	ans.Item = &item
	return ans
}

// openBlockers collects the keys of the open blockers of is and of each of
// its ancestors, in first-seen order. A "blocks" dependency frees its item
// only when the blocker is closed: any other status, a custom one included,
// still blocks. bd show gives a dependency only its id and type, so each
// blocker's status is fetched with find. The parent chain is walked with a
// visited set, so a cycle in parent links ends the walk instead of looping.
// A blocker or parent that cannot be fetched is unreachable: the adapter
// cannot tell whether the item is blocked, and a run must never start on a
// possibly-blocked item.
func openBlockers(r *runner, first bdIssue) ([]string, *gungnir.TrackerError) {
	unreachable := func(what, id string, failed *gungnir.TrackerError) *gungnir.TrackerError {
		return &gungnir.TrackerError{
			Kind:    gungnir.TrackerErrorUnreachable,
			Message: fmt.Sprintf("cannot tell whether %s is blocked: fetching %s %s failed: %s", first.ID, what, id, failed.Message),
		}
	}
	var blocked []string
	seen := map[string]bool{}
	visited := map[string]bool{first.ID: true}
	for current := first; ; {
		for _, d := range current.Dependencies {
			on, kind := d.target()
			if kind != "blocks" || on == "" {
				continue
			}
			blocker, failed := find(r, on)
			if failed != nil {
				return nil, unreachable("blocker", on, failed)
			}
			if blocker.Status != "closed" && !seen[on] {
				seen[on] = true
				blocked = append(blocked, on)
			}
		}
		parent := current.parent()
		if parent == "" || visited[parent] {
			return blocked, nil
		}
		visited[parent] = true
		next, failed := find(r, parent)
		if failed != nil {
			return nil, unreachable("parent", parent, failed)
		}
		current = next
	}
}

const unreadableShow = "bd show answered output this adapter cannot read"

// find is the issue whose id is exactly key. bd also takes a part of an id, and so would read, change or delete
// another issue than the one asked for.
func find(r *runner, key string) (bdIssue, *gungnir.TrackerError) {
	out, fail := r.run("--json", "show", "--", key)
	if fail != nil {
		return bdIssue{}, &gungnir.TrackerError{Kind: classify(fail, true), Message: fail.msg}
	}
	issues, err := parseIssues(out)
	if err != nil || len(issues) != 1 || issues[0].ID == "" {
		return bdIssue{}, &gungnir.TrackerError{Kind: gungnir.TrackerErrorUnreachable, Message: unreadableShow}
	}
	if issues[0].ID != key {
		return bdIssue{}, &gungnir.TrackerError{Kind: gungnir.TrackerErrorNotFound, Message: "bd has no issue with the id " + key}
	}
	return issues[0], nil
}

const unreadableList = "bd list answered output this adapter cannot read"

func list(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, r *runner) gungnir.TrackerAnswer {
	out, fail := r.run("--json", "list", "--all", "--limit", "0")
	if fail != nil {
		return refuse(ans, classify(fail, false), fail.msg)
	}
	issues, err := parseIssues(out)
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableList)
	}
	items := []gungnir.TrackerWireItem{}
	leftOut := 0
	for _, is := range issues {
		item, err := is.wire()
		if err != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableList)
		}
		switch {
		case len(req.States) == 0 || slices.Contains(req.States, is.Status):
			items = append(items, item)
		case len(req.MappedStates) > 0 && !slices.Contains(req.MappedStates, is.Status):
			// Excluded by the States filter, and in no stage's status: count it, so the caller can say so.
			// Without mapped_states the adapter cannot tell, so left_out stays 0 as before.
			leftOut++
		}
	}
	ans.Items, ans.LeftOut = items, leftOut
	return ans
}

const unreadableAdd = "bd answered output this adapter cannot read"

// bdNewStatus is the status bd gives a new issue.
const bdNewStatus = "open"

func add(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, r *runner) gungnir.TrackerAnswer {
	body := ""
	if req.Body != nil {
		body = *req.Body
	}
	switch {
	case req.Title == "" || strings.ContainsAny(req.Title, "\x00\n\r"):
		return refuse(ans, gungnir.TrackerErrorInvalid, "the title is empty or holds a line break")
	case req.ID == "":
		return refuse(ans, gungnir.TrackerErrorInvalid, "add needs an id")
	case strings.Contains(body, "\x00"), strings.Contains(req.ID, "\x00"):
		return refuse(ans, gungnir.TrackerErrorInvalid, "the request holds a NUL byte")
	}
	return r.changing(ans, func(ans gungnir.TrackerAnswer) gungnir.TrackerAnswer {
		ref := "ygg-add:" + req.ID

		out, fail := r.run("--json", "list", "--all", "--limit", "0")
		if fail != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, fail.msg)
		}
		existing, err := parseIssues(out)
		if err != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableList)
		}
		var current *bdIssue
		for i := range existing {
			if existing[i].ExternalRef == ref {
				current = &existing[i]
				break
			}
		}
		created := current == nil
		if created {
			sections := splitBodySections(body)
			create := []string{"--json", "create", "--title=" + req.Title, "--description=" + sections.Description, "--external-ref=" + ref}
			if sections.Design != "" {
				create = append(create, "--design="+sections.Design)
			}
			if sections.Acceptance != "" {
				create = append(create, "--acceptance="+sections.Acceptance)
			}
			if len(req.Labels) > 0 {
				create = append(create, "--labels="+strings.Join(req.Labels, ","))
			}
			if req.Type != "" {
				create = append(create, "--type="+req.Type)
			}
			if req.Parent != "" {
				create = append(create, "--parent="+req.Parent)
			}
			for _, dep := range req.DependsOn {
				create = append(create, "--deps=blocked-by:"+dep)
			}
			out, fail = r.run(create...)
			if fail != nil {
				return refuse(ans, gungnir.TrackerErrorUnreachable, fail.msg)
			}
			made, err := parseIssues(out)
			if err != nil || len(made) != 1 || made[0].ID == "" {
				return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableAdd)
			}
			current = &made[0]
		}
		id := current.ID

		// A repeated add finishes a first one that stopped before its status was set, and moves nothing else: an issue
		// that has left bd's default status may have been moved by a person.
		if req.State != "" && current.Status != req.State && (created || current.Status == bdNewStatus) {
			if _, fail = r.run("--json", "update", id, "--status="+req.State); fail != nil {
				low := strings.ToLower(fail.msg)
				if !strings.Contains(low, "invalid status") && !strings.Contains(low, "unknown status") {
					return refuse(ans, gungnir.TrackerErrorUnreachable, fail.msg)
				}
				if created {
					if _, del := r.run("--json", "delete", id, "--force"); del != nil {
						return refuse(ans, gungnir.TrackerErrorUnreachable, del.msg)
					}
					r.changed = false // the item it made is gone again
				}
				return refuse(ans, gungnir.TrackerErrorUnknownState, "bd has no status "+req.State)
			}
		}

		out, fail = r.run("--json", "show", id)
		if fail != nil {
			return refuse(ans, gungnir.TrackerErrorUnreachable, fail.msg)
		}
		shown, err := parseIssues(out)
		if err != nil || len(shown) != 1 {
			return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableAdd)
		}
		return addAnswer(ans, shown[0])
	})
}

func addAnswer(ans gungnir.TrackerAnswer, is bdIssue) gungnir.TrackerAnswer {
	item, err := is.wire()
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, unreadableAdd)
	}
	ans.Item = &item
	return ans
}

// remove deletes the issue; --force keeps bd from asking for a confirmation.
func remove(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, r *runner) gungnir.TrackerAnswer {
	if req.Key == "" || strings.HasPrefix(req.Key, "-") || strings.Contains(req.Key, "\x00") {
		return refuse(ans, gungnir.TrackerErrorInvalid, "the key is empty, starts with - or holds a NUL byte")
	}
	return r.changing(ans, func(ans gungnir.TrackerAnswer) gungnir.TrackerAnswer {
		if _, failed := find(r, req.Key); failed != nil {
			return refuse(ans, failed.Kind, failed.Message)
		}
		if _, fail := r.run("--json", "delete", req.Key, "--force"); fail != nil {
			return refuse(ans, classify(fail, true), fail.msg)
		}
		return ans
	})
}

const commentMarker = "<!-- ygg-comment-id: "

type bdComment struct {
	Text string `json:"text"`
}

func update(ans gungnir.TrackerAnswer, req gungnir.TrackerRequest, r *runner) gungnir.TrackerAnswer {
	body := ""
	if req.Body != nil {
		body = *req.Body
	}
	switch {
	case strings.ContainsAny(req.Title, "\x00\n\r"):
		return refuse(ans, gungnir.TrackerErrorInvalid, "the title holds a NUL or a line break")
	case req.Comment != "" && req.ID == "":
		return refuse(ans, gungnir.TrackerErrorInvalid, "a comment needs an id")
	case strings.Contains(body, "\x00"), strings.Contains(req.Comment, "\x00"), strings.Contains(req.ID, "\x00"):
		return refuse(ans, gungnir.TrackerErrorInvalid, "the request holds a NUL byte")
	}
	return r.changing(ans, func(ans gungnir.TrackerAnswer) gungnir.TrackerAnswer {
		shown, failed := find(r, req.Key)
		if failed != nil {
			return refuse(ans, failed.Kind, failed.Message)
		}
		var fail *bdFailure
		if req.Expected != "" && shown.Status != req.Expected {
			ans = refuse(ans, gungnir.TrackerErrorMoved,
				fmt.Sprintf("%s is %s, not %s", req.Key, shown.Status, req.Expected))
			ans.Error.State = shown.Status
			return ans
		}

		args := []string{"--json", "update"}
		if req.Title != "" {
			args = append(args, "--title="+req.Title)
		}
		if req.Body != nil {
			args = append(args, "--description="+body)
		}
		if req.State != "" {
			args = append(args, "--status="+req.State)
		}
		if len(args) > 2 {
			args = append(args, "--", req.Key)
			if _, fail = r.run(args...); fail != nil {
				kind := updateFailure(r, req, fail)
				if kind == gungnir.TrackerErrorUnknownState {
					return refuse(ans, kind, "bd has no status "+req.State)
				}
				return refuse(ans, kind, fail.msg)
			}
		}

		if req.Comment != "" {
			if fail := addComment(r, req); fail != nil {
				return refuse(ans, gungnir.TrackerErrorUnreachable, fail.msg)
			}
		}
		return ans
	})
}

// updateFailure says what a failed bd update means.
func updateFailure(r *runner, req gungnir.TrackerRequest, fail *bdFailure) gungnir.TrackerErrorKind {
	if req.State == "" || fail.missing {
		return gungnir.TrackerErrorUnreachable
	}
	low := strings.ToLower(fail.msg)
	if strings.Contains(low, "invalid status") || strings.Contains(low, "unknown status") {
		return gungnir.TrackerErrorUnknownState
	}
	if _, again := r.run("--json", "show", "--", req.Key); again == nil {
		return gungnir.TrackerErrorTransitionRefused
	}
	return gungnir.TrackerErrorUnreachable
}

// addComment adds the comment unless the last comment with this id already has this text. bd cannot edit a comment, so
// other text under the same id is a further comment, and the last one is current. bd lists comments oldest first.
func addComment(r *runner, req gungnir.TrackerRequest) *bdFailure {
	marker := commentMarker + req.ID + " -->"
	out, fail := r.run("--json", "comments", "--", req.Key)
	if fail != nil {
		return fail
	}
	var have []bdComment
	if err := json.Unmarshal(out, &have); err != nil {
		return &bdFailure{msg: "bd comments answered output this adapter cannot read"}
	}
	current := ""
	for _, c := range have {
		if c.Text == marker || strings.HasSuffix(c.Text, "\n"+marker) {
			current = c.Text
		}
	}
	if current == req.Comment+"\n"+marker {
		return nil
	}
	_, fail = r.run("--json", "comments", "add", "--", req.Key, req.Comment+"\n"+marker)
	return fail
}
