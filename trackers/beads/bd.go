// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ouroboric-dev/gungnir"
)

const (
	bdTimeout   = 30 * time.Second
	maxBDOutput = 64 << 20
	maxBDStderr = 500
	tokenEnv    = "YGG_TRACKER_TOKEN" //nolint:gosec // the name of a variable, not a credential
)

// bdFailure is a failed call to bd.
type bdFailure struct {
	msg     string
	missing bool
	empty   bool // a pull found a remote with no tracker data
}

// classify says which error kind a failure is: not_found only for a call that named a key.
func classify(f *bdFailure, hasKey bool) gungnir.TrackerErrorKind {
	if hasKey && !f.missing {
		low := strings.ToLower(f.msg)
		if strings.Contains(low, "not found") || strings.Contains(low, "no issue found") ||
			strings.Contains(low, "ambiguous issue id") {
			return gungnir.TrackerErrorNotFound
		}
	}
	return gungnir.TrackerErrorUnreachable
}

// limitWriter keeps at most max bytes and records that more came.
type limitWriter struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); len(p) > room {
		w.over = true
		w.buf.Write(p[:room])
		return 0, errors.New("output limit reached")
	}
	w.buf.Write(p)
	return len(p), nil
}

func bdEnv(scope string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "BEADS_") || strings.HasPrefix(name, "BD_") || name == tokenEnv {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "BEADS_DIR="+filepath.Join(scope, ".beads"))
}

// runner runs the commands of bd for one request, in the way that the entry's settings name.
type runner struct {
	scope string // as the request gives it
	s     settings

	began      time.Time // by now, for the rule of the time that is left
	end        time.Time // no phase runs past it
	checksEnd  time.Time
	workEnd    time.Time // when the commands that do the work have used their share
	removeLeft time.Duration
	pullShare  time.Duration
	pushShare  time.Duration

	podman      string // the program, once checked
	checked     bool
	checkFailed *bdFailure
	changed     bool // a command that writes has succeeded in a container, and was not undone

	stop context.Context // ends what runs when it is done; nil is never

	state *state // of an entry that syncs
	wrote bool   // a command that writes was started

	notices []string // what bd said that it merged by itself
	stuck   bool     // a container could not be removed, and may write still
	why     string   // why what is marked was not sent, where a sync of this request failed
	synced  bool     // this request pushed, and that succeeded
}

func newRunner(scope string, s settings) *runner {
	total := limits.checks + limits.alone
	if s.sync {
		total = syncTotal()
	}
	return &runner{scope: scope, s: s, began: now(), end: time.Now().Add(total), removeLeft: limits.remove, pullShare: limits.pull, pushShare: limits.push}
}

// deadline is when a phase that starts now, with this share, has to end.
func (r *runner) deadline(share time.Duration) time.Time {
	if end := time.Now().Add(share); end.Before(r.end) {
		return end
	}
	return r.end
}

// checksDeadline is when the checks have used their share, which they have together.
func (r *runner) checksDeadline() time.Time {
	if r.checksEnd.IsZero() {
		r.checksEnd = r.deadline(limits.checks)
	}
	return r.checksEnd
}

// base is the context of what the runner starts.
func (r *runner) base() context.Context {
	if r.stop != nil {
		return r.stop
	}
	return context.Background()
}

// bdRun is how one command of bd went.
type bdRun struct {
	stdout, stderr []byte
	fail           *bdFailure
	exited         bool   // bd itself ended with a code that is not 0
	cut            bool   // the time ran out
	why, left      string // of a container that was to be removed: what happened, and the text for one that could not be
}

// dir is the folder bd works in: the one that was judged, where the entry has settings, since the request's path may
// lead elsewhere by now.
func (r *runner) dir() string {
	if r.s.dir != "" {
		return r.s.dir
	}
	return r.scope
}

// run runs one command of the work, pinned to the scope's database, and returns its standard output. In an entry that
// syncs, a command that writes starts only with time left for it, and after the mark is made.
func (r *runner) run(args ...string) ([]byte, *bdFailure) {
	if !r.s.container && !r.s.sync {
		ctx, cancel := context.WithTimeout(context.Background(), bdTimeout)
		defer cancel()
		res := hostBD(ctx, r.dir(), args, nil, "bd did not answer within 30s", false)
		return res.stdout, res.fail
	}
	if r.workEnd.IsZero() {
		share := limits.alone
		if r.s.sync {
			share = limits.work
		}
		r.workEnd = r.deadline(share)
	}
	if r.s.sync && writes(args) {
		if time.Until(r.workEnd) < limits.beforeWrite {
			msg := "too little time is left for the change; nothing was written"
			if r.wrote {
				msg = "too little time is left for the rest of the change"
			}
			return nil, &bdFailure{msg: msg, missing: true}
		}
		if err := r.state.mark(); err != nil {
			return nil, &bdFailure{msg: oneLine("the mark cannot be made, so bd did not write: " + err.Error()), missing: true}
		}
		r.wrote = true
	}
	res := r.exec(r.workEnd, plain, args)
	// In a container, container records this; on the host of an entry that syncs, here.
	r.changed = r.changed || (r.s.sync && res.fail == nil && writes(args))
	return res.stdout, res.fail
}

// exec runs one command of bd, in the shape sh, and ends it at end. A pull and a push are of the syncing shape.
func (r *runner) exec(end time.Time, sh shape, args []string) bdRun {
	if r.s.container {
		return r.container(end, sh, args)
	}
	ctx, cancel := context.WithDeadline(r.base(), end)
	defer cancel()
	var env []string
	if sh == syncing && (r.s.auth == "ssh-agent" || r.s.auth == "") && r.s.socket != "" {
		env = []string{"SSH_AUTH_SOCK=" + r.s.socket}
	}
	late := "bd did not answer in time"
	if writes(args) {
		late += "; a change may have been made"
	}
	return hostBD(ctx, r.dir(), args, env, late, r.s.sync)
}

// hostBD runs the bd on PATH in dir, with more variables after the others. With group, bd gets a process group of its
// own and a cut-off ends the group: in an entry that syncs, a program that bd started could else push after the lock is
// free.
func hostBD(ctx context.Context, dir string, args, more []string, late string, group bool) bdRun {
	path, err := exec.LookPath("bd")
	if err != nil {
		return bdRun{fail: &bdFailure{msg: "bd was not found on PATH", missing: true}}
	}
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // path from LookPath("bd"); arguments are fixed by the adapter, no shell
	cmd.Dir = dir
	cmd.Env = append(bdEnv(dir), more...)
	stdout := &limitWriter{max: maxBDOutput}
	stderr := &limitWriter{max: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if group {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	err = cmd.Run()
	res := bdRun{stdout: stdout.buf.Bytes(), stderr: stderr.buf.Bytes()}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		res.cut, res.fail = true, &bdFailure{msg: late}
	case stdout.over:
		res.fail = &bdFailure{msg: "bd answered more than 64 MiB"}
	case errors.As(err, &exit):
		res.exited, res.fail = true, &bdFailure{msg: oneLine(failureText(stderr.buf.String(), stdout.buf.Bytes()))}
	case err != nil:
		res.fail = &bdFailure{msg: oneLine("bd did not run: " + err.Error())}
	}
	if res.fail != nil {
		res.stdout = nil
		if res.exited {
			res.stdout = stdout.buf.Bytes()
		}
	}
	return res
}

// failureText is what bd said about a failure: its standard error, or else the error of the JSON object that some
// failures print on standard output alone. A failure that says nothing still needs a text: the protocol refuses an
// empty message, and ygg would then lose the error.
func failureText(stderr string, stdout []byte) string {
	if strings.TrimSpace(stderr) != "" {
		return stderr
	}
	var said struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(stdout, &said) != nil || strings.TrimSpace(said.Error) == "" {
		return "bd failed and said nothing"
	}
	return said.Error
}

// oneLine makes bd's standard error one line of at most 500 bytes, without the token.
func oneLine(s string) string {
	if tok := os.Getenv(tokenEnv); tok != "" {
		s = strings.ReplaceAll(s, tok, "[redacted]")
	}
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(strings.TrimSpace(s))
	if len(s) > maxBDStderr {
		s = strings.ToValidUTF8(s[:maxBDStderr], "")
	}
	return s
}
