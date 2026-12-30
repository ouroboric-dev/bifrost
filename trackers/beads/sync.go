// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/ouroboric-dev/gungnir"
)

var now = time.Now // tests set it

// syncTotal is the shares of a change that syncs, but for the removal of late containers, which comes after any of them.
func syncTotal() time.Duration {
	return limits.lock + limits.checks + limits.pull + limits.work + limits.push
}

const (
	nothing = "; nothing was written"
	unsent  = "; the change is safe on this machine; the next operation tries again, and bifrost-beads sync sends it now"
	// earlierUnsent is said by a request that wrote nothing of its own.
	earlierUnsent = "; an earlier change is safe on this machine and was not sent yet; the next operation tries again"
)

// changing runs do, which writes, with the syncs around it where the entry syncs.
func (r *runner) changing(ans gungnir.TrackerAnswer, do func(gungnir.TrackerAnswer) gungnir.TrackerAnswer) gungnir.TrackerAnswer {
	if !r.s.sync {
		return do(ans)
	}
	return r.change(ans, func() gungnir.TrackerAnswer { return do(ans) })
}

// change takes the lock, pulls, calls do and pushes when the mark is there. do marks before it writes (run).
func (r *runner) change(ans gungnir.TrackerAnswer, do func() gungnir.TrackerAnswer) gungnir.TrackerAnswer {
	st, err := openState(r.s.dir)
	if err != nil {
		return refuse(ans, gungnir.TrackerErrorUnreachable, oneLine("the state folder cannot be used: "+err.Error()+nothing))
	}
	r.state = st
	unlock, err := st.lock(r.deadline(limits.lock), syscall.LOCK_EX)
	if err != nil {
		r.why = oneLine(err.Error())
		return refuse(ans, gungnir.TrackerErrorUnreachable, r.why+nothing)
	}
	defer unlock()
	if fail := r.pull(); fail != nil {
		r.why = strings.Replace(fail.msg, nothing, "", 1)
		return refuse(ans, gungnir.TrackerErrorUnreachable, fail.msg)
	}
	if syncTotal()-now().Sub(r.began) < limits.beforeWork {
		r.why = "too little time was left to send it"
		return refuse(ans, gungnir.TrackerErrorUnreachable, "too little time is left for the change"+nothing)
	}
	ans = do()
	// The mark, and not what do did: it sends an older change too, also when this one was refused.
	if st.marked() {
		r.why = "a container could not be removed and may write still, so nothing was sent"
		if !r.stuck {
			r.why = r.push()
		}
		r.synced = r.why == ""
	}
	return ans
}

// say sets not_sent, after the operation and in this place alone, for an answer that did not follow a sync that
// succeeded: from the mark, or else from held. A mark that is made while the push runs is for the next sync.
func (r *runner) say(ans gungnir.TrackerAnswer) gungnir.TrackerAnswer {
	if r.state == nil || r.synced {
		return ans
	}
	var says string
	switch {
	case r.state.marked() && r.wrote:
		says = unsent
	case r.state.marked():
		says = earlierUnsent
	case r.state.has("held"):
		says = "; edits may be unsent"
	default:
		return ans
	}
	if r.why == "" {
		ans.NotSent = strings.TrimPrefix(says, "; ")
	} else {
		ans.NotSent = r.why + says
	}
	return ans
}

// pull brings the copy up to date: the checks, then bd dolt pull. It writes nothing of its own.
func (r *runner) pull() *bdFailure {
	if fail := r.ready(); fail != nil {
		return fail
	}
	if fail := r.checkRemote(); fail != nil {
		return &bdFailure{msg: fail.msg + nothing}
	}
	if why := r.checkCache(); why != "" {
		return &bdFailure{msg: why + nothing}
	}
	return r.fetch()
}

// ready checks, before a sync in containers, what needs none: the database, the engine and the image, and the agent
// when the entry reaches the remote through it.
func (r *runner) ready() *bdFailure {
	if !r.s.container {
		return nil
	}
	if fail := r.check(); fail != nil {
		return fail
	}
	if r.s.auth == "ssh-agent" || r.s.auth == "" {
		if fail := r.agent(); fail != nil {
			return &bdFailure{msg: fail.msg + nothing}
		}
	}
	return nil
}

// agent checks the SSH agent.
func (r *runner) agent() *bdFailure {
	ctx, cancel := context.WithDeadline(context.Background(), r.checksDeadline())
	defer cancel()
	if err := checkAgent(ctx, r.s); err != nil {
		return &bdFailure{msg: err.Error()}
	}
	return nil
}

// The line that bd 1.4.2 begins its failure of a pull with: of a git repository that holds no tracker data, of one with
// no commit, and of a tracker whose history is not this database's. Each is a whole line, since what a server says of
// itself lands in bd's error too.
const (
	saidNoData   = "Error: fetch from origin/main: Error 1105: fetch failed: no branches found in remote 'origin'"
	saidDiverged = "Error: merge origin/main: Error 1105: no common ancestor"
)

var saidNoCommit = regexp.MustCompile(`^Error: fetch from origin/main: Error 1105: git remote has no branches: ` +
	`cannot push to "[^"]*"; initialize the repository with an initial branch/commit first$`)

// errorLine is the first line of bd's own that says what failed: nothing that a server said can come before it.
func errorLine(stderr []byte) string {
	for _, l := range strings.Split(string(stderr), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Error:") {
			return l
		}
	}
	return ""
}

// notice keeps the lines in which bd says what it merged by itself, cleaned.
func (r *runner) notice(said string) {
	for _, l := range strings.Split(said, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Notice:") {
			r.notices = append(r.notices, oneLine(scrub(l)))
		}
	}
}

// fetch is bd dolt pull.
func (r *runner) fetch() *bdFailure {
	res := r.exec(r.deadline(r.pullShare), syncing, []string{"dolt", "pull"})
	why, said := outcome("pull", res)
	r.notice(said)
	var failed string // bd's own line, when bd ran to its end
	if res.exited {
		failed = errorLine(res.stderr)
	}
	switch {
	case why == "":
		// A record that cannot be written makes the next read pull again, which is the safe side.
		_ = r.state.writeTime("last-pull", now())
		return nil
	case strings.Contains(strings.ToLower(said), "merge conflict"):
		return &bdFailure{msg: oneLine("this machine's copy and the tracker's disagree, so a person must decide" + nothing + ": " + why)}
	case res.cut:
		return &bdFailure{msg: "the pull did not end in time" + res.left + nothing}
	case failed == saidNoData:
		return &bdFailure{
			msg: "the pull failed: the remote holds no tracker data; if this tracker is new, bifrost-beads sync --first " +
				"sends it; if not, check the setting remote" + res.left + nothing,
			empty: true,
		}
	case saidNoCommit.MatchString(failed):
		return &bdFailure{msg: "the pull failed: the remote is a Git repository with no commit; make its first commit, " +
			"such as a README.md, then run bifrost-beads sync --first" + res.left + nothing}
	case failed == saidDiverged:
		return &bdFailure{msg: "the remote holds another tracker, so nothing was pushed; move this folder's .beads away and " +
			"run bifrost-beads bootstrap" + res.left + nothing}
	}
	return &bdFailure{msg: "the pull failed: " + why + res.left + nothing}
}

// push sends what is marked and returns why it did not, or "".
func (r *runner) push() string {
	// Again: the work ran since the pull.
	if why := r.checkCache(); why != "" {
		return why
	}
	// bd was asked before the pull; its own file of the remotes is read again.
	if why := r.checkState(); why != "" {
		return why
	}
	if err := r.state.sending(); err != nil {
		return oneLine("the push did not start: " + err.Error())
	}
	res := r.exec(r.deadline(r.pushShare), syncing, []string{"dolt", "push"})
	why, said := outcome("push", res)
	r.notice(said)
	switch {
	case why == "":
		// What cannot be removed or written here is done again by a later sync.
		_ = r.state.sent()
		_ = r.state.writeTime("last-sync", now())
		return ""
	case res.cut:
		return "the push did not end in time" + res.left
	}
	return "the push failed: " + why + res.left
}

// checkRemote asks the database for its remotes, and wants exactly the one that the settings name.
func (r *runner) checkRemote() *bdFailure {
	if r.s.remote == "" {
		return nil
	}
	res := r.exec(r.checksDeadline(), plain, []string{"--json", "dolt", "remote", "list"})
	if res.fail != nil {
		return &bdFailure{msg: oneLine("the database's remotes cannot be asked: " + scrub(res.fail.msg))}
	}
	v, err := decodeOnce(res.stdout)
	remotes, isList := v.([]any)
	unread := &bdFailure{msg: "bd dolt remote list answered output this adapter cannot read"}
	if err != nil || !isList {
		return unread
	}
	for _, remote := range remotes {
		if !exactKeys(remote, "name", "url", "sql_url", "status") {
			return unread
		}
	}
	const other = "the database's remote is not the one that the setting remote names"
	if len(remotes) != 1 {
		return &bdFailure{msg: other}
	}
	remote, _ := remotes[0].(map[string]any)
	if remote["name"] != "origin" || remote["url"] != r.s.remote || remote["sql_url"] != r.s.remote {
		return &bdFailure{msg: other}
	}
	if why := r.checkState(); why != "" {
		return &bdFailure{msg: why}
	}
	return nil
}

var noSync = regexp.MustCompile(`(?i)no remote|disabled|skipping`)

// outcome is why a pull or a push did not succeed, fit for an answer, or "" when it did; and all that bd printed. bd
// also exits 0 when it has no remote, so only its own line "Pull complete." or "Push complete." counts.
func outcome(step string, res bdRun) (why, said string) {
	said = string(res.stdout) + "\n" + string(res.stderr)
	var lines []string
	for _, l := range strings.Split(said, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	complete := strings.ToUpper(step[:1]) + step[1:] + " complete."
	pick := func(match func(string) bool) string {
		if i := slices.IndexFunc(lines, match); i >= 0 {
			return lines[i]
		}
		return ""
	}
	switch {
	case res.fail == nil && slices.Contains(lines, complete):
		return "", said
	case res.fail == nil:
		why = pick(noSync.MatchString)
		if why == "" {
			why = "bd did not say that the " + step + " is complete"
		}
	case res.exited:
		why = pick(func(l string) bool { return strings.HasPrefix(l, "Error:") })
		if why == "" && len(lines) > 0 {
			why = lines[len(lines)-1]
		}
		why = strings.TrimPrefix(why, "Error: ")
		if why == "" {
			why = "bd failed and said nothing"
		}
	case res.why != "":
		why = res.why
	default:
		why = res.fail.msg
	}
	return oneLine(scrub(why)), said
}

var (
	doubleQuoted = regexp.MustCompile(`"[^"]*"`)
	singleQuoted = regexp.MustCompile(`(^|[\s(:=])('[^']*')`)
	keyName      = regexp.MustCompile(`(?i)^[("']?(id_[a-z0-9_-]+|[^ ]*\.(pem|key|ppk))[)"':;,.]*$`)
)

// scrub takes out of bd's text what may name a key file or hold a password, since an SSH client may name one in its
// error, and makes every control and format character a space. [path] stands for each word that holds / or @, starts
// with ~ or looks like the name of a key file, for the word after "load key", and for each quoted text that holds / or
// follows the word key.
func scrub(text string) string {
	text = strings.Map(func(c rune) rune {
		if isControl(c) || unicode.Is(unicode.Cf, c) {
			return ' '
		}
		return c
	}, text)
	for _, re := range []*regexp.Regexp{doubleQuoted, singleQuoted} {
		var out strings.Builder
		done := 0
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			from, to := m[len(m)-2], m[len(m)-1] // the quoted text, with its quotes
			before := strings.TrimRight(strings.TrimRightFunc(text[done:from], unicode.IsSpace), ":=")
			if strings.Contains(text[from:to], "/") || strings.HasSuffix(strings.ToLower(before), "key") {
				out.WriteString(text[done:from] + "[path]")
				done = to
			}
		}
		text = out.String() + text[done:]
	}
	words := strings.Split(text, " ")
	for i, w := range words {
		afterLoadKey := i >= 2 && strings.EqualFold(words[i-2], "load") && strings.EqualFold(words[i-1], "key")
		if strings.ContainsAny(w, "/@") || strings.HasPrefix(w, "~") || keyName.MatchString(w) || (afterLoadKey && w != "[path]:") {
			words[i] = "[path]"
		}
	}
	return strings.Join(words, " ")
}
