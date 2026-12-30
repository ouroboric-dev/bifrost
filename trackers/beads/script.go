// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// StepLimit is how long a pull and a push of the command sync have, each; tests shorten it.
var StepLimit = time.Minute

// BootstrapLimit is how long after which the engine ends the container of bootstrap by itself: it has the agent's
// socket, and a program that is killed cannot remove it. Tests shorten it.
var BootstrapLimit = 10 * time.Minute

// secondLook is how long after a removal that found no container the program looks once more: the engine may still make
// the container of a podman that is gone.
const secondLook = time.Second

// longestLimit is the longest --limit of bd, a day.
const longestLimit = 24 * 60 * 60

// ScriptInterface is the number that "bifrost-beads version" prints. It goes up when a script would need a newer
// program, or when a check of a sync gets stricter. Two: the settings auth, creds and env name how a sync reaches
// the remote, and a script that sets them needs a program that takes them.
const ScriptInterface = 2

// The exit codes of the program's own. bd's own pass through, and podman's 125 to 127 for a container that failed.
const (
	// refusedCode says that the program refused, and what was asked for did not start.
	refusedCode = 120
	// limitCode says that the command was ended at its --limit, as timeout(1) says it.
	limitCode = 124
	// failedCode says that the program failed after what was asked for had started.
	failedCode = 125
	// defaultWait is how long a command waits for the lock.
	defaultWait = 60 * time.Second
)

// command is one command line of the second face.
type command struct {
	name    string
	changes bool
	wait    time.Duration
	bd      []string // the arguments after --

	hold, release bool // of mark
	first         bool // of sync: the remote holds no tracker yet, and the person says to send this database to it

	limit  int           // of the container that pass starts; 0 is none
	cutoff time.Duration // of bd --limit: the engine and this program both end the command then; 0 is none

	started bool // what was asked for has started: a failure from here on is no refusal

	r              *runner
	stdin          io.Reader
	stdout, stderr io.Writer
}

// Script serves a person and their scripts, and returns the exit code.
func Script(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Before anything else: a script asks which program it has, and it reads and starts nothing.
	if len(args) == 1 && args[0] == "version" {
		_, _ = fmt.Fprintf(stdout, "bifrost-beads %d\n", ScriptInterface)
		return 0
	}
	code := refusedCode
	c, err := parseCommand(args)
	if err == nil {
		c.stdin, c.stdout, c.stderr = stdin, stdout, stderr
		var passed int
		if passed, err = c.do(); err == nil {
			return passed
		}
		if c.started {
			code = failedCode
		}
	}
	_, _ = fmt.Fprintf(stderr, "bifrost-beads: %s\n", oneLine(err.Error()))
	return code
}

// collected is the values of --set. It takes every value, since the flag package repeats one that is not taken, and a
// remote may hold a password.
type collected []string

func (c *collected) String() string     { return "" }
func (c *collected) Set(v string) error { *c = append(*c, v); return nil }

func parseCommand(args []string) (*command, error) {
	c := &command{name: args[0]}
	f := flag.NewFlagSet(c.name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var scope string
	var sets collected
	wait, limit := int(defaultWait/time.Second), 0
	f.StringVar(&scope, "scope", "", "")
	f.Var(&sets, "set", "")
	switch c.name {
	case "bd":
		f.BoolVar(&c.changes, "changes", false, "")
		f.IntVar(&limit, "limit", 0, "")
		f.IntVar(&wait, "wait", wait, "")
	case "sync":
		f.IntVar(&wait, "wait", wait, "")
		f.BoolVar(&c.first, "first", false, "")
	case "bootstrap", "status":
	case "version":
		return nil, errors.New("version takes no argument")
	case "mark":
		f.BoolVar(&c.hold, "hold", false, "")
		f.BoolVar(&c.release, "release", false, "")
	default:
		return nil, errors.New("the commands are bd, sync, bootstrap, status, mark and version")
	}
	if err := f.Parse(args[1:]); err != nil {
		return nil, err
	}
	rest := f.Args()
	if c.name != "bd" && len(rest) > 0 {
		return nil, fmt.Errorf("%s takes no argument after its flags", c.name)
	}
	if c.name == "bd" {
		at := len(args) - len(rest)
		if len(rest) == 0 || args[at-1] != "--" {
			return nil, errors.New("bd takes its arguments after --")
		}
		c.bd = rest
	}
	if c.hold && c.release {
		return nil, errors.New("mark takes --hold or --release, not both")
	}
	if c.name == "bd" {
		if err := judgeArgs(c.bd); err != nil {
			return nil, err
		}
	}
	if wait < 0 {
		return nil, errors.New("--wait takes a number of seconds")
	}
	c.wait = time.Duration(wait) * time.Second
	if limit < 0 {
		return nil, errors.New("--limit takes a number of seconds")
	}
	if limit > longestLimit {
		return nil, fmt.Errorf("--limit takes a number of seconds, at most a day (%d)", longestLimit)
	}
	c.cutoff = time.Duration(limit) * time.Second
	c.limit = limit

	in := map[string]string{}
	for _, set := range sets {
		name, value, ok := strings.Cut(set, "=")
		if _, twice := in[name]; !ok || twice {
			return nil, errors.New("--set takes NAME=VALUE, each name once")
		}
		in[name] = value
	}
	s, err := parseSettings(scope, in)
	if err == nil && len(in) == 0 {
		// The places are judged for this face also with no setting, and the folder is used resolved.
		err = s.judgePlaces(scope)
	}
	if err != nil {
		return nil, err
	}
	// podman picks no engine of its own.
	if s.container && os.Getenv("CONTAINER_HOST") == "" {
		return nil, errors.New("run=container needs CONTAINER_HOST, which names the engine")
	}
	if (c.name == "sync" || c.name == "mark") && !s.sync {
		return nil, fmt.Errorf("%s needs an entry that syncs", c.name)
	}
	// A scope folder that is not there is a mistake, and its state folder says nothing of any tracker.
	if c.name == "status" || c.name == "mark" {
		if info, err := os.Stat(s.dir); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("the scope folder %s is not there", scope)
		}
	}
	c.r = newRunner(scope, s)
	return c, nil
}

// do runs the command. An error is a refusal of the program itself.
func (c *command) do() (int, error) {
	switch c.name {
	case "sync":
		return c.sync()
	case "bootstrap":
		return c.bootstrap()
	case "status":
		return 0, c.status()
	case "mark":
		return 0, c.mark()
	}
	return c.runBD()
}

// The global flags of bd 1.4.2, those that take a value and those that do not.
var (
	valueFlags = []string{"-C", "--directory", "--db", "--database", "--actor", "--format", "--dolt-auto-commit", "--mem-profile"}
	plainFlags = []string{"--json", "--sandbox", "--readonly", "--global", "--cpu-profile", "-v", "--verbose", "-q", "--quiet",
		"--ignore-schema-skew", "--no-color", "-h", "--help", "-V", "--version"}
)

// syncSteps are the commands of bd that reach the remote, or drop what came from it: none runs outside the lock.
// federation is refused whole, since its status reaches the remote as its sync does. init --remote reaches one too and
// passes: bd init makes a database only where there is none, and only on the host is there a network for it.
var syncSteps = []string{"sync", "federation", "bootstrap", "dolt pull", "dolt push", "dolt remote reset-data"}

// judgeArgs refuses the arguments of bd that ask for a sync step, and a flag before the command that it does not know,
// since it cannot tell whether the next argument is that flag's value.
func judgeArgs(args []string) error {
	command := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			name, _, attached := strings.Cut(a, "=")
			switch {
			case slices.Contains(valueFlags, name):
				if !attached {
					i++ // its value
				}
			case slices.Contains(plainFlags, name), strings.HasPrefix(a, "-C") && len(a) > 2:
			default:
				return fmt.Errorf("the flag %s before bd's command is not one this program knows; put it after the command", printable(name))
			}
			continue
		}
		command = strings.TrimPrefix(command+" "+a, " ")
		if slices.Contains(syncSteps, command) {
			use := "sync"
			if command == "bootstrap" {
				use = command
			}
			return fmt.Errorf("%s runs outside the lock here; use bifrost-beads %s", command, use)
		}
		if !slices.ContainsFunc(syncSteps, func(s string) bool { return strings.HasPrefix(s, command+" ") }) {
			return nil
		}
	}
	return nil
}

func (c *command) openState() (*state, error) {
	st, err := openState(c.r.s.dir)
	if err != nil {
		return nil, fmt.Errorf("the state folder cannot be used: %w", err)
	}
	return st, nil
}

// status prints what the state folder holds, and starts no program.
func (c *command) status() error {
	st, err := c.openState()
	if err != nil {
		return err
	}
	at := func(name string) string {
		text := st.record(name)
		if text == "" {
			return "never"
		}
		utc := inUTC(text)
		if when, err := time.Parse(time.RFC3339, utc); err == nil && !(name == "last-sync" && when.After(now())) {
			return utc
		}
		return "not known"
	}
	unsent := "no"
	switch marked, held := st.marked(), st.has("held"); {
	case marked && held:
		unsent = "yes, and held"
	case marked:
		unsent = "yes"
	case held:
		unsent = "held, edits may be unsent"
	}
	_, err = fmt.Fprintf(c.stdout, "last pull: %s\nlast sync: %s\nunsent change: %s\n", at("last-pull"), at("last-sync"), unsent)
	return err
}

func (c *command) mark() error {
	st, err := c.openState()
	if err != nil {
		return err
	}
	switch {
	case c.hold:
		err = st.hold()
	case c.release:
		err = st.release()
	default:
		err = st.mark()
	}
	if err != nil {
		return fmt.Errorf("the mark cannot be made: %w", err)
	}
	return nil
}

// bootstrap makes the first copy of a tracker in a new folder inside the scope folder, and moves .beads into the scope
// folder only when bd made it whole: a first copy that fails, or is killed, leaves nothing that looks like a database.
func (c *command) bootstrap() (int, error) {
	r := c.r
	if r.s.remote == "" {
		return 0, errors.New("bootstrap needs an entry that syncs, with the setting remote")
	}
	beads := filepath.Join(r.s.dir, ".beads")
	free := func() error {
		if _, err := os.Lstat(beads); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the scope folder %s has a .beads already", r.scope)
		}
		return nil
	}
	if err := free(); err != nil {
		return 0, err
	}
	if r.s.container {
		fail := r.engine()
		if fail == nil && (r.s.auth == "ssh-agent" || r.s.auth == "") {
			fail = r.agent()
		}
		if fail != nil {
			return 0, errors.New(fail.msg)
		}
	}
	st, err := openState(r.s.dir)
	if err != nil {
		return 0, fmt.Errorf("the state folder cannot be used: %w", err)
	}
	unlock, err := st.lock(time.Now().Add(c.wait), syscall.LOCK_EX)
	if err != nil {
		return 0, err
	}
	defer unlock()
	// Another bootstrap may have ended while this one waited.
	if err := free(); err != nil {
		return 0, err
	}
	sweepBootstraps(r.s.dir)

	scope := r.s.dir
	dir, err := os.MkdirTemp(r.s.dir, ".bootstrap-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := writeConfig(dir, r.s.remote); err != nil {
		return 0, err
	}
	r.s.dir = dir // what the container gets in place of the scope folder
	c.bd, c.limit = []string{"bootstrap", "--yes"}, int(BootstrapLimit/time.Second)
	stdout := c.stdout
	c.stdout = c.stderr // what bd says of the clone is no output of this program
	started := time.Now()
	code, err := c.pass(syncing)
	c.stdout = stdout
	if code != 0 && r.s.container && time.Since(started) >= BootstrapLimit {
		_, _ = fmt.Fprintf(c.stderr, "bifrost-beads: the engine stopped bootstrap at its limit of %s, and the scope folder is as it was\n", limitText(BootstrapLimit))
	}
	if err != nil || code != 0 {
		return code, err
	}
	const none = "bd made no database, and the scope folder is as it was"
	if _, err := os.Stat(filepath.Join(dir, ".beads", "metadata.json")); err != nil {
		return 0, errors.New(none)
	}
	// The copy is moved into place only when a sync would run with it. The clone may have used the time of a request.
	r.end, r.checksEnd = time.Now().Add(limits.checks+StepLimit), time.Time{}
	why := r.checkCache()
	if why == "" {
		if fail := r.checkRemote(); fail != nil {
			why = fail.msg
		}
	}
	if why != "" {
		return 0, fmt.Errorf("the scope folder is as it was, since the copy that bd made is not one a sync runs with: %s", why)
	}
	if err := os.Rename(filepath.Join(dir, ".beads"), filepath.Join(scope, ".beads")); err != nil {
		return 0, fmt.Errorf("the database could not be moved into place: %w", err)
	}
	// A record that cannot be written makes the next read pull again, which is the safe side.
	_ = st.writeTime("last-pull", now())
	_ = st.writeTime("last-sync", now())
	return 0, nil
}

// limitText is a limit as a person says it.
func limitText(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return d.String()
}

// bootstrapName is the name that os.MkdirTemp gives the folder of a bootstrap.
var bootstrapName = regexp.MustCompile(`^\.bootstrap-[0-9]+$`)

// sweepBootstraps removes what a bootstrap that was killed left in the scope folder: folders, no links, with such a
// name, of the operator. The caller holds the lock alone, so no bootstrap of this program runs.
func sweepBootstraps(scope string) {
	found, _ := os.ReadDir(scope)
	for _, e := range found {
		if !e.IsDir() || !bootstrapName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if sys, ok := info.Sys().(*syscall.Stat_t); ok && int(sys.Uid) == os.Getuid() {
			_ = os.RemoveAll(filepath.Join(scope, e.Name()))
		}
	}
}

// writeConfig writes the config that bd bootstrap clones from. The remote is a text quoted by an encoder, since a JSON
// string is a double-quoted text of YAML.
func writeConfig(dir, remote string) error {
	var quoted bytes.Buffer
	enc := json.NewEncoder(&quoted)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(remote); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ".beads", "config.yaml"), []byte("sync:\n  remote: "+quoted.String()), 0o600)
}

// sync pulls and pushes under the lock. A pull or a push that fails is exit code 1 and one line, not a refusal.
func (c *command) sync() (int, error) {
	r := c.r
	r.pullShare, r.pushShare = StepLimit, StepLimit
	// The time of the request starts when the lock is there; until then only the checks run.
	r.end = time.Now().Add(limits.checks)
	if fail := r.ready(); fail != nil {
		return 0, errors.New(fail.msg)
	}
	st, err := openState(r.s.dir)
	if err != nil {
		return 0, fmt.Errorf("the state folder cannot be used: %w", err)
	}
	r.state = st
	unlock, err := st.lock(time.Now().Add(c.wait), syscall.LOCK_EX)
	if err != nil {
		return c.notSynced(err.Error()), nil
	}
	defer unlock()
	sweepBootstraps(r.s.dir)
	// A signal from here on ends the container that runs, and the lock is freed only after it is removed.
	stop, ended := context.WithCancel(context.Background())
	defer ended()
	signals, caught := make(chan os.Signal, 1), atomic.Int32{}
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		select {
		case s := <-signals:
			if number, ok := s.(syscall.Signal); ok {
				caught.Store(int32(number)) //nolint:gosec // a signal's number
			}
			ended()
		case <-stop.Done():
		}
	}()
	r.stop = stop
	r.end, r.checksEnd = time.Now().Add(limits.checks+2*StepLimit), time.Time{}
	code, err := c.pullAndPush()
	if n := caught.Load(); n != 0 && (code != 0 || err != nil) {
		left := ""
		if r.stuck {
			left = "; a container could not be removed"
		}
		c.notSynced("a signal ended the sync" + left)
		return 128 + int(n), nil
	}
	return code, err
}

func (c *command) pullAndPush() (int, error) {
	r := c.r
	if fail := r.checkRemote(); fail != nil {
		if r.base().Err() != nil {
			return 1, nil
		}
		return 0, errors.New(fail.msg)
	}
	if why := r.checkCache(); why != "" {
		return 0, errors.New(why)
	}
	quiet := r.base()
	why := ""
	c.started = true
	fail := r.fetch()
	switch {
	// Only the person who says --first decides that a remote with nothing on it is to be filled.
	case c.first && fail == nil:
		why = "the remote already holds a tracker, so nothing was pushed; use bifrost-beads sync"
	case c.first && fail.empty:
		// Marked first: a push that fails, or is stopped, leaves the change known as not sent.
		if err := r.state.mark(); err != nil {
			return 0, fmt.Errorf("the mark cannot be made: %w", err)
		}
		if why = r.push(); why != "" {
			why += "; run bifrost-beads sync --first again"
		}
	case fail == nil:
		why = r.push()
	default:
		why = strings.Replace(fail.msg, nothing, "", 1)
	}
	for _, line := range r.notices {
		_, _ = fmt.Fprintln(c.stderr, line)
	}
	switch {
	case why == "":
		return 0, nil
	case quiet.Err() != nil:
		return 1, nil // the signal is told by the caller, in one line
	}
	return c.notSynced(why), nil
}

func (c *command) notSynced(why string) int {
	_, _ = fmt.Fprintf(c.stderr, "not synced: %s\n", oneLine(why))
	return 1
}

// runBD runs one command of bd and never syncs. With --changes it marks, and holds the lock shared where it gets it.
func (c *command) runBD() (int, error) {
	r := c.r
	if r.s.container {
		if fail := r.check(); fail != nil {
			return 0, errors.New(fail.msg)
		}
	}
	if !c.changes || !r.s.sync {
		return c.pass(plain)
	}
	st, err := openState(r.s.dir)
	if err != nil {
		return 0, fmt.Errorf("the state folder cannot be used: %w", err)
	}
	// A sync that holds the lock for too long does not stop the command: the mark after it is for the next one.
	if unlock, err := st.lock(time.Now().Add(c.wait), syscall.LOCK_SH); err == nil {
		defer unlock()
	}
	if err := st.mark(); err != nil {
		return 0, fmt.Errorf("the mark cannot be made: %w", err)
	}
	code, err := c.pass(plain)
	// Again in every case: a sync may have begun before the command wrote.
	if marked := st.mark(); marked != nil && err == nil {
		err = fmt.Errorf("the mark cannot be made: %w", marked)
	}
	return code, err
}

// pass runs bd, which it does not end itself, in the shape sh, its output and its exit code passed through.
func (c *command) pass(sh shape) (int, error) {
	r := c.r
	input := slices.ContainsFunc(c.bd, func(a string) bool { return a == "-" || a == "--stdin" || strings.HasSuffix(a, "=-") })
	var cmd *exec.Cmd
	name := ""
	if r.s.container {
		name = containerName(r.s.name)
		cmd = exec.Command(r.podman, containerArgs(r.s, r.s.dir, sh, name, input, c.limit, c.bd)...) //nolint:gosec // path from LookPath("podman"); no shell
		var extra []string
		if sh == syncing {
			extra = r.s.envNames()
		}
		cmd.Env = podmanEnv(extra)
	} else {
		path, err := exec.LookPath("bd")
		if err != nil {
			return 0, errors.New("bd was not found on PATH")
		}
		cmd = exec.Command(path, c.bd...) //nolint:gosec // the operator's own command line, with no shell
		cmd.Dir, cmd.Env = r.s.dir, bdEnv(r.s.dir)
		if sh == syncing && (r.s.auth == "ssh-agent" || r.s.auth == "") && r.s.socket != "" {
			cmd.Env = append(cmd.Env, "SSH_AUTH_SOCK="+r.s.socket)
		}
	}
	if input {
		cmd.Stdin = c.stdin
	}
	cmd.Stdout, cmd.Stderr = c.stdout, c.stderr
	var end func()
	if c.cutoff > 0 && name == "" && !isTerminal(c.stdin) {
		// A group of its own, so that the limit ends what bd started too. Not at a terminal: a group behind it cannot
		// read what a person types.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if c.cutoff > 0 {
		// Only the program that runs is ended here. A container is removed below, once that program is gone: it starts
		// nothing more then, and one that was just starting cannot outlive the removal.
		end = func() {
			if cmd.SysProcAttr != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				return
			}
			_ = cmd.Process.Kill()
		}
	}
	began := time.Now()
	code, signalled, err := follow(cmd, c.cutoff, end)
	c.started = c.started || cmd.Process != nil
	// The engine may have ended the container before this program did: the time says that it was the limit.
	cut := c.cutoff > 0 && (code != 0 || err != nil) && time.Since(began) >= c.cutoff
	// Ending podman by a signal does not end its container.
	removed := true
	if (signalled || cut) && name != "" {
		var found bool
		if found, removed = r.removeFound(name); removed && !found {
			time.Sleep(secondLook)
			_, removed = r.removeFound(name)
		}
	}
	if !removed {
		_, _ = fmt.Fprintf(c.stderr, "bifrost-beads: the container %s could not be removed\n", name)
	}
	if cut {
		_, _ = fmt.Fprintf(c.stderr, "bifrost-beads: bd ran past its limit of %d s and was ended; what it changed may stand\n",
			int(c.cutoff/time.Second))
		return limitCode, nil
	}
	return code, err
}

// isTerminal says that r is a terminal: the file answers the question for its settings.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	var settings syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&settings))) //nolint:gosec // the ioctl that asks
	return errno == 0
}

// follow runs cmd to its end, and calls end after the time limit, where there is one. The program lives through a signal
// that would end it, and hands it to cmd, so that what follows the command is still done. The code of a command that a
// signal ended is 128 and the signal's number.
func follow(cmd *exec.Cmd, limit time.Duration, end func()) (code int, signalled bool, err error) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return 0, false, fmt.Errorf("%s did not run: %w", cmd.Args[0], err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	var after <-chan time.Time
	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		after = timer.C
	}
	for {
		select {
		case <-after:
			end()
		case s := <-signals:
			if number, ok := s.(syscall.Signal); ok && cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid {
				_ = syscall.Kill(-cmd.Process.Pid, number)
				continue
			}
			_ = cmd.Process.Signal(s)
		case err := <-ended:
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					return 128 + int(status.Signal()), true, nil
				}
				return exit.ExitCode(), false, nil
			}
			return 0, false, err
		}
	}
}
