// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"strings"
	"syscall"
	"time"
)

// tooOld says whether a read wants a pull: no record, no time, a time after now, or older than the limit. With a
// limit of 0 it always does: a record holds whole seconds, so two reads in one second would else count as no time.
func tooOld(last string, now time.Time, limit time.Duration) bool {
	at, err := time.Parse(time.RFC3339, last)
	return limit == 0 || err != nil || at.After(now) || now.Sub(at) > limit
}

// pulledWhen says in words when the copy was last pulled. It repeats the record only when that is a past time.
func pulledWhen(last string, now time.Time) string {
	if last == "" {
		return "the copy was never pulled"
	}
	at, err := time.Parse(time.RFC3339, last)
	if err != nil || at.After(now) {
		return "when the copy was last pulled is not known"
	}
	return "the copy was last pulled " + inUTC(last)
}

// inUTC is the time of a record as an answer holds it. The caller has read it as a time: it is not too old.
func inUTC(last string) string {
	at, err := time.Parse(time.RFC3339, last)
	if err != nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// beforeRead syncs when the copy is too old or the mark is there, and returns what the answer says about the copy.
// What it could not send, it leaves to say.
func (r *runner) beforeRead() (stale, asOf string) {
	st, err := openState(r.s.dir)
	if err != nil {
		return oneLine("the state folder cannot be used: " + err.Error() +
			"; when the copy was last pulled, and whether a change is unsent, is not known"), ""
	}
	r.state = st
	last, wanted := r.wantsSync()
	if !wanted {
		return "", inUTC(last)
	}
	why := ""
	if unlock, err := st.lock(r.deadline(limits.lock), syscall.LOCK_EX); err != nil {
		why = oneLine(err.Error())
		r.why = why
	} else {
		defer unlock()
		// Another command may have synced while this one waited.
		if last, wanted = r.wantsSync(); !wanted {
			return "", inUTC(last)
		}
		why = r.syncForRead()
	}
	switch {
	case why == "":
		return "", ""
	case !tooOld(last, now(), r.s.pullAfter):
		return "", inUTC(last)
	}
	return why + "; " + pulledWhen(last, now()), ""
}

// wantsSync is the record of the last pull, and whether it or the mark asks for a sync.
func (r *runner) wantsSync() (last string, wanted bool) {
	last = r.state.record("last-pull")
	return last, r.state.marked() || tooOld(last, now(), r.s.pullAfter)
}

// syncForRead pulls, and pushes where the mark is there; the caller holds the lock. It returns why no pull was made, or
// "". A push that fails fails no read: it is only why the change is not sent.
func (r *runner) syncForRead() string {
	if fail := r.pull(); fail != nil {
		r.why = strings.Replace(fail.msg, nothing, "", 1)
		return r.why
	}
	// While held is there, something writes that makes no mark of each edit, so the push is made without one.
	if r.state.marked() || r.state.has("held") {
		r.why = r.push()
		r.synced = r.why == ""
	}
	return ""
}
