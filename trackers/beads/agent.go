// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
)

// checkAgent asks ssh-add -l at the socket and compares the one key with the fingerprint. It adds and loads nothing.
func checkAgent(ctx context.Context, s settings) error {
	path, err := exec.LookPath("ssh-add")
	if err != nil {
		return errors.New("ssh-add was not found on PATH")
	}
	cmd := exec.CommandContext(ctx, path, "-l") //nolint:gosec // path from LookPath("ssh-add"); a fixed argument, no shell
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "SSH_AUTH_SOCK=" + s.socket}
	cmd.WaitDelay = waitDelay
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1:
		return errors.New("the SSH agent holds no key")
	case ctx.Err() != nil || err != nil:
		return errors.New("the SSH agent is not running")
	}
	keys := strings.Split(strings.TrimSpace(string(out)), "\n")
	if fields := strings.Fields(keys[0]); len(keys) != 1 || len(fields) < 2 || fields[1] != s.fingerprint {
		return errors.New("the SSH agent holds another key than the one the settings name")
	}
	return nil
}
