// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// shape is which of the two containers bd runs in.
type shape int

const (
	plain   shape = iota // no network
	syncing              // the network and the agent's socket
)

// sshCommand makes the git calls of one container share one SSH connection, whose control socket lies on no mount.
const sshCommand = "ssh -o ControlMaster=auto -o ControlPath=/tmp/cm-%C -o ControlPersist=60"

// limits are the shares of the time of one request; tests shorten them. ygg ends an adapter at 60 seconds.
var limits = struct{ checks, work, remove time.Duration }{
	checks: 3 * time.Second,
	work:   40 * time.Second, // the commands of bd together, in an entry that does not sync
	remove: 3 * time.Second,
}

// containerArgs is the one place that writes the arguments of podman run for bd. scope is the folder with its links
// resolved.
func containerArgs(s settings, scope string, sh shape, name string, stdin bool, bd []string) []string {
	args := []string{"run", "--rm"}
	if stdin {
		args = append(args, "-i")
	}
	args = append(args, "--name", name, "--cpus", "1", "--memory", "1g", "--userns=keep-id", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--pull=never",
		// The engine would otherwise put its own proxy variables in, a password with them.
		"--http-proxy=false")
	if sh == syncing {
		args = append(args, "-v", s.socket+":/agent.sock", "-e", "SSH_AUTH_SOCK=/agent.sock",
			"-e", "GIT_SSH_COMMAND="+sshCommand)
	} else {
		args = append(args, "--network", "none")
	}
	args = append(args, "-e", "HOME=/tmp", "-e", "BEADS_DIR=/data/.beads", "-e", "BEADS_ACTOR="+s.actor,
		"-e", "BD_DISABLE_METRICS=1", "-e", "BD_NON_INTERACTIVE=1",
		"-v", scope+":/data:z", "-w", "/data", "--entrypoint", "bd", s.image)
	return append(args, bd...)
}

// podmanEnv is all that podman gets of the adapter's environment: no token and no agent.
func podmanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "PATH", name == "HOME", name == "TMPDIR", name == "CONTAINER_HOST",
			name == "LANG", name == "LANGUAGE", strings.HasPrefix(name, "LC_"):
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

// podman runs one podman command, for no longer than ctx allows. started says whether the program ran at all.
func podman(ctx context.Context, path string, args []string) (stdout, stderr *limitWriter, started bool, err error) {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // path from LookPath("podman"); no shell, and no value of a setting is read as an option
	cmd.Env = podmanEnv()
	stdout = &limitWriter{max: maxBDOutput}
	stderr = &limitWriter{max: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	return stdout, stderr, cmd.Process != nil, err
}

// check looks, before the first container of a request, for the database, the engine and the image. It never builds or
// pulls an image.
func (r *runner) check() *bdFailure {
	if info, err := os.Stat(filepath.Join(r.s.dir, ".beads")); err != nil || !info.IsDir() {
		return &bdFailure{msg: oneLine("the scope folder " + r.scope + " holds no .beads"), missing: true}
	}
	path, err := exec.LookPath("podman")
	if err != nil {
		return &bdFailure{msg: "podman was not found on PATH", missing: true}
	}
	r.podman = path
	ctx, cancel := context.WithTimeout(context.Background(), limits.checks)
	defer cancel()
	_, _, _, err = podman(ctx, path, []string{"image", "exists", r.s.image})
	var exit *exec.ExitError
	switch {
	case ctx.Err() == nil && err == nil:
		return nil
	case ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1:
		return &bdFailure{msg: oneLine("the image " + r.s.image + " is missing"), missing: true}
	}
	return &bdFailure{msg: "the container engine does not answer", missing: true}
}

// container runs bd in a new container of the plain shape and returns its standard output.
func (r *runner) container(args []string) ([]byte, *bdFailure) {
	if !r.checked {
		r.checked, r.checkFailed = true, r.check()
	}
	if r.checkFailed != nil {
		return nil, r.checkFailed
	}
	if r.workEnd.IsZero() {
		r.workEnd = time.Now().Add(limits.work)
	}
	// Only a command that writes can leave a change behind.
	change := ""
	if writes(args) {
		change = "; a change may have been made"
	}
	const late = "bd did not answer in time"
	if !time.Now().Before(r.workEnd) {
		return nil, &bdFailure{msg: late, missing: true}
	}
	ctx, cancel := context.WithDeadline(context.Background(), r.workEnd)
	defer cancel()
	name := containerName(r.s.name)
	stdout, stderr, started, err := podman(ctx, r.podman, containerArgs(r.s, r.s.dir, plain, name, false, args))
	var exit *exec.ExitError
	exited := errors.As(err, &exit)
	var msg string
	switch {
	case ctx.Err() != nil:
		msg = late
	case !started:
		return nil, &bdFailure{msg: oneLine("podman did not run: " + err.Error()), missing: true}
	case stdout.over:
		msg = "podman failed: bd answered more than 64 MiB"
	case exited && exit.ExitCode() > 0 && exit.ExitCode() < 125:
		return nil, &bdFailure{msg: oneLine(failureText(stderr.buf.String(), stdout.buf.Bytes()))}
	case err != nil:
		// podman's own codes, podman killed, or its output held open.
		said := stderr.buf.String()
		if strings.TrimSpace(said) == "" {
			said = err.Error()
		}
		msg = "podman failed: " + oneLine(said)
	default:
		r.changed = r.changed || writes(args)
		return stdout.buf.Bytes(), nil
	}
	// Ending podman, or losing it, does not end its container.
	msg += change
	if !r.remove(name) {
		msg += "; the container " + name + " could not be removed"
	}
	return nil, &bdFailure{msg: msg, missing: true}
}

// writes reports that the bd command of args, which start with --json, can change the database.
func writes(args []string) bool {
	switch args[1] {
	case "show", "list":
		return false
	case "comments":
		return args[2] == "add"
	}
	return true
}

// remove ends and removes the container name at once, and says whether it did.
func (r *runner) remove(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), limits.remove)
	defer cancel()
	_, _, _, err := podman(ctx, r.podman, []string{"rm", "-f", "-t", "0", name})
	return err == nil && ctx.Err() == nil
}
