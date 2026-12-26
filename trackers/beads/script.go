// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bytes"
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
	"slices"
	"strings"
	"syscall"
	"time"
)

// StepLimit is how long a pull and a push of the command sync have, each; tests shorten it.
var StepLimit = time.Minute

const (
	// refusedCode is the exit code of every refusal of the program itself, as podman's for a container it did not start.
	refusedCode = 125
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

	r              *runner
	stdin          io.Reader
	stdout, stderr io.Writer
}

// Script serves a person and their scripts, and returns the exit code.
func Script(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c, err := parseCommand(args)
	if err == nil {
		c.stdin, c.stdout, c.stderr = stdin, stdout, stderr
		var code int
		if code, err = c.do(); err == nil {
			return code
		}
	}
	_, _ = fmt.Fprintf(stderr, "bifrost-beads: %s\n", oneLine(err.Error()))
	return refusedCode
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
	wait := int(defaultWait / time.Second)
	f.StringVar(&scope, "scope", "", "")
	f.Var(&sets, "set", "")
	switch c.name {
	case "bd":
		f.BoolVar(&c.changes, "changes", false, "")
		f.IntVar(&wait, "wait", wait, "")
	case "sync":
		f.IntVar(&wait, "wait", wait, "")
	case "bootstrap", "status":
	case "mark":
		f.BoolVar(&c.hold, "hold", false, "")
		f.BoolVar(&c.release, "release", false, "")
	default:
		return nil, errors.New("the commands are bd, sync, bootstrap, status and mark")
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
		if step := syncStep(c.bd); step != "" {
			return nil, fmt.Errorf("dolt %s runs outside the lock here; use bifrost-beads sync", step)
		}
	}
	if wait < 0 {
		return nil, errors.New("--wait takes a number of seconds")
	}
	c.wait = time.Duration(wait) * time.Second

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

// syncStep is the pull or push that the arguments of bd ask for, or "". The word dolt counts where every argument
// before it is a flag or follows one.
func syncStep(args []string) string {
	flagged := func(a string) bool { return strings.HasPrefix(a, "-") }
	for i, a := range args {
		if a == "dolt" {
			for _, next := range args[i+1:] {
				if flagged(next) {
					continue
				}
				if next == "pull" || next == "push" {
					return next
				}
				return ""
			}
			return ""
		}
		if !flagged(a) && (i == 0 || !flagged(args[i-1])) {
			return ""
		}
	}
	return ""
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
		if utc := inUTC(text); utc != "" {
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
		if fail == nil {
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

	dir, err := os.MkdirTemp(r.s.dir, ".bootstrap-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := writeConfig(dir, r.s.remote); err != nil {
		return 0, err
	}
	r.s.dir = dir // what the container gets in place of the scope folder
	c.bd = []string{"bootstrap", "--yes"}
	stdout := c.stdout
	c.stdout = c.stderr // what bd says of the clone is no output of this program
	code, err := c.pass(syncing)
	c.stdout = stdout
	if err != nil || code != 0 {
		return code, err
	}
	const none = "bd made no database, and the scope folder is as it was"
	if _, err := os.Stat(filepath.Join(dir, ".beads", "metadata.json")); err != nil {
		return 0, errors.New(none)
	}
	if err := os.Rename(filepath.Join(dir, ".beads"), beads); err != nil {
		return 0, fmt.Errorf("the database could not be moved into place: %w", err)
	}
	// A record that cannot be written makes the next read pull again, which is the safe side.
	_ = st.writeTime("last-pull", now())
	_ = st.writeTime("last-sync", now())
	return 0, nil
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
	r.end, r.checksEnd = time.Now().Add(limits.checks+2*StepLimit), time.Time{}
	if fail := r.checkRemote(); fail != nil {
		return 0, errors.New(fail.msg)
	}
	if why := r.checkCache(); why != "" {
		return 0, errors.New(why)
	}
	if fail := r.fetch(); fail != nil {
		return c.notSynced(strings.Replace(fail.msg, nothing, "", 1)), nil
	}
	if why := r.push(); why != "" {
		return c.notSynced(why), nil
	}
	return 0, nil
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

// pass runs bd with no limit of time, in the shape sh, its output and its exit code passed through.
func (c *command) pass(sh shape) (int, error) {
	r := c.r
	input := slices.ContainsFunc(c.bd, func(a string) bool { return a == "-" || strings.HasSuffix(a, "=-") })
	var cmd *exec.Cmd
	name := ""
	if r.s.container {
		name = containerName(r.s.name)
		cmd = exec.Command(r.podman, containerArgs(r.s, r.s.dir, sh, name, input, 0, c.bd)...) //nolint:gosec // path from LookPath("podman"); no shell
		cmd.Env = podmanEnv()
	} else {
		path, err := exec.LookPath("bd")
		if err != nil {
			return 0, errors.New("bd was not found on PATH")
		}
		cmd = exec.Command(path, c.bd...) //nolint:gosec // the operator's own command line, with no shell
		cmd.Dir, cmd.Env = r.s.dir, bdEnv(r.s.dir)
		if sh == syncing && r.s.socket != "" {
			cmd.Env = append(cmd.Env, "SSH_AUTH_SOCK="+r.s.socket)
		}
	}
	if input {
		cmd.Stdin = c.stdin
	}
	cmd.Stdout, cmd.Stderr = c.stdout, c.stderr
	code, signalled, err := follow(cmd)
	// Ending podman by a signal does not end its container.
	if signalled && name != "" && !r.remove(name) {
		_, _ = fmt.Fprintf(c.stderr, "bifrost-beads: the container %s could not be removed\n", name)
	}
	return code, err
}

// follow runs cmd to its end. The program lives through a signal that would end it, and hands it to cmd, so that what
// follows the command is still done. The code of a command that a signal ended is 128 and the signal's number.
func follow(cmd *exec.Cmd) (code int, signalled bool, err error) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return 0, false, fmt.Errorf("%s did not run: %w", cmd.Args[0], err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for {
		select {
		case s := <-signals:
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
