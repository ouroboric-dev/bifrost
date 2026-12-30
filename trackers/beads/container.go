// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// shape is which of the two containers bd runs in.
type shape int

const (
	plain   shape = iota // no network
	syncing              // the network and the agent's socket
)

// bdHardening is set on every bd container, in both shapes: it runs no hook, uses the image's own git and ssh settings
// and sends no usage event. One list, so the shapes cannot drift apart.
var bdHardening = []string{
	"-e", "GIT_DIR=/dev/null", "-e", "BD_NO_HOOKS=1", "-e", "BD_DISABLE_METRICS=1", "-e", "DOLT_METRICS_DISABLED=1",
	"-e", "GIT_CONFIG_COUNT=1", "-e", "GIT_CONFIG_KEY_0=core.hooksPath", "-e", "GIT_CONFIG_VALUE_0=/dev/null",
	"-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_ALLOW_PROTOCOL=ssh",
	"-e", "GIT_SSH_COMMAND=" + sshCommand, "-e", "DOLT_SSH_COMMAND=/bin/false",
}

// sshCommand has git's ssh read only the image's own ssh config. The git calls of one container share one SSH
// connection only where that file says so; this command does not.
const sshCommand = "ssh -F /etc/ssh/ssh_config.d/00-ouroboric.conf"

// limits are the shares of the time of one request; tests shorten them. ygg ends an adapter at 60 seconds.
var limits = struct{ lock, checks, pull, work, push, remove, beforeWork, beforeWrite, alone time.Duration }{
	lock: 13 * time.Second, checks: 3 * time.Second, pull: 9 * time.Second, work: 8 * time.Second,
	push: 19 * time.Second, remove: 3 * time.Second,
	beforeWork:  27 * time.Second, // for the work and the push, or a change does not start its work
	beforeWrite: 3 * time.Second,  // of the work's share, or no command that writes starts
	alone:       40 * time.Second, // the commands of bd together, in an entry that does not sync
}

// waitDelay is how long the output of a program that has ended, or was ended, is still waited for.
const waitDelay = 500 * time.Millisecond

// containerArgs is the one place that writes the arguments of podman run for bd. scope is the folder with its links
// resolved. limit is the seconds after which the engine ends the container by itself, when the adapter was killed and
// cannot; 0 is none.
func containerArgs(s settings, scope string, sh shape, name string, stdin bool, limit int, bd []string) []string {
	args := []string{"run", "--rm"}
	if stdin {
		args = append(args, "-i")
	}
	args = append(args, "--name", name, "--cpus", "1", "--memory", "1g", "--userns=keep-id", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pull=never",
		// The engine would otherwise put its own proxy variables in, a password with them.
		"--http-proxy=false")
	if limit > 0 {
		args = append(args, "--timeout", strconv.Itoa(limit))
	}
	if sh == syncing {
		switch s.auth {
		case "creds":
			args = append(args, "-v", s.creds+":/tmp/.dolt:ro,z")
		case "env":
			for _, name := range s.envNames() {
				args = append(args, "-e", name)
			}
		case "none":
			// No credential enters the container; unreachable for containers, refused in parseAuth.
		default: // ssh-agent, and an entry that does not say: the agent's socket
			args = append(args, "-v", s.socket+":/agent.sock", "-e", "SSH_AUTH_SOCK=/agent.sock")
		}
	} else {
		args = append(args, "--network", "none")
	}
	args = append(args, bdHardening...)
	args = append(args, "-e", "HOME=/tmp", "-e", "BEADS_DIR=/data/.beads", "-e", "BEADS_ACTOR="+s.actor,
		"-e", "BD_NON_INTERACTIVE=1",
		"-v", scope+":/data:z", "-w", "/data", "--entrypoint", "bd", s.image)
	return append(args, bd...)
}

// podmanEnv is all that podman gets of the adapter's environment: no token and no agent, except the variables that
// extra names, which are the ones an auth: env entry passes through for the syncing shape alone.
func podmanEnv(extra []string) []string {
	named := make(map[string]bool, len(extra))
	for _, name := range extra {
		named[name] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "PATH", name == "HOME", name == "TMPDIR", name == "CONTAINER_HOST",
			name == "LANG", name == "LANGUAGE", strings.HasPrefix(name, "LC_"), named[name]:
			env = append(env, kv)
		}
	}
	return env
}

func containerName(word string) string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	return word + "-bd-" + hex.EncodeToString(b[:])
}

// podman runs one podman command, for no longer than ctx allows. started says whether the program ran at all. extra
// names the variables that podman also gets, for a syncing container of an auth: env entry.
func podman(ctx context.Context, path string, args []string, extra []string) (stdout, stderr *limitWriter, started bool, err error) {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // path from LookPath("podman"); no shell, and no value of a setting is read as an option
	cmd.Env = podmanEnv(extra)
	stdout = &limitWriter{max: maxBDOutput}
	stderr = &limitWriter{max: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	err = cmd.Run()
	return stdout, stderr, cmd.Process != nil, err
}

// check looks, before the first container of a request, for the database, the engine and the image. It never builds or
// pulls an image.
func (r *runner) check() *bdFailure {
	if r.checked {
		return r.checkFailed
	}
	r.checked, r.checkFailed = true, r.look()
	return r.checkFailed
}

func (r *runner) look() *bdFailure {
	if info, err := os.Stat(filepath.Join(r.s.dir, ".beads")); err != nil || !info.IsDir() {
		return &bdFailure{msg: oneLine("the scope folder " + r.scope + " holds no .beads"), missing: true}
	}
	return r.engine()
}

// engine looks for the engine and the image.
func (r *runner) engine() *bdFailure {
	path, err := exec.LookPath("podman")
	if err != nil {
		return &bdFailure{msg: "podman was not found on PATH", missing: true}
	}
	r.podman = path
	ctx, cancel := context.WithDeadline(context.Background(), r.checksDeadline())
	defer cancel()
	_, _, _, err = podman(ctx, path, []string{"image", "exists", r.s.image}, nil)
	var exit *exec.ExitError
	switch {
	case ctx.Err() == nil && err == nil:
		return nil
	case ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1:
		return &bdFailure{msg: oneLine("the image " + r.s.image + " is missing"), missing: true}
	}
	return &bdFailure{msg: "the container engine does not answer", missing: true}
}

// container runs bd in a new container of the shape sh, and ends it at end.
func (r *runner) container(end time.Time, sh shape, args []string) bdRun {
	if fail := r.check(); fail != nil {
		return bdRun{fail: fail}
	}
	// Only a command that writes can leave a change behind.
	change := ""
	if writes(args) {
		change = "; a change may have been made"
	}
	const late = "bd did not answer in time"
	if !time.Now().Before(end) || r.base().Err() != nil {
		return bdRun{cut: true, fail: &bdFailure{msg: late, missing: true}}
	}
	ctx, cancel := context.WithDeadline(r.base(), end)
	defer cancel()
	name := containerName(r.s.name)
	limit := int(math.Ceil(time.Until(end).Seconds())) + 2 // a little above the command's own time
	var extra []string
	if sh == syncing {
		extra = r.s.envNames()
	}
	stdout, stderr, started, err := podman(ctx, r.podman, containerArgs(r.s, r.s.dir, sh, name, false, limit, args), extra)
	res := bdRun{stdout: stdout.buf.Bytes(), stderr: stderr.buf.Bytes()}
	var exit *exec.ExitError
	exited := errors.As(err, &exit)
	var msg string
	switch {
	case ctx.Err() != nil:
		res.cut, msg = true, late
	case !started:
		res.fail = &bdFailure{msg: oneLine("podman did not run: " + err.Error()), missing: true}
		return res
	case stdout.over:
		msg = "podman failed: bd answered more than 64 MiB"
	case exited && exit.ExitCode() > 0 && exit.ExitCode() < 125:
		res.exited, res.fail = true, &bdFailure{msg: oneLine(failureText(stderr.buf.String(), stdout.buf.Bytes()))}
		return res
	case err != nil:
		// podman's own codes, podman killed, or its output held open.
		said := stderr.buf.String()
		if strings.TrimSpace(said) == "" {
			said = err.Error()
		}
		msg = "podman failed: " + oneLine(said)
	default:
		r.changed = r.changed || writes(args)
		return res
	}
	// Ending podman, or losing it, does not end its container.
	res.why = msg
	if !r.remove(name) {
		res.left = "; the container " + name + " could not be removed"
		r.stuck = true
	}
	res.fail = &bdFailure{msg: msg + change + res.left, missing: true}
	return res
}

// writes reports that the bd command of args can change the database.
func writes(args []string) bool {
	switch args[1] {
	case "show", "list", "dolt": // of dolt, only "remote list" is asked with --json
		return false
	case "comments":
		return args[2] == "add"
	}
	return args[0] == "--json"
}

// remove ends and removes the container name at once, and says whether it did. The removals of one request share their
// time; one that comes after it is used up still has a quarter of it, so that it is at least asked for.
func (r *runner) remove(name string) bool {
	_, ok := r.removeFound(name)
	return ok
}

// removeFound is remove, and says whether there was a container to remove: podman then prints its name.
func (r *runner) removeFound(name string) (found, ok bool) {
	share := max(r.removeLeft, limits.remove/4)
	start := time.Now()
	defer func() { r.removeLeft -= time.Since(start) }()
	ctx, cancel := context.WithTimeout(context.Background(), share)
	defer cancel()
	out, _, _, err := podman(ctx, r.podman, []string{"rm", "-f", "-t", "0", name}, nil)
	return strings.TrimSpace(out.buf.String()) != "", err == nil && ctx.Err() == nil
}
