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

	podman      string // the program, once checked
	checked     bool
	checkFailed *bdFailure
	workEnd     time.Time // when the commands in containers have used their share
	changed     bool      // a command that writes has succeeded in a container, and was not undone
}

// run runs bd in the scope's folder, pinned to the scope's database, and returns its standard output.
func (r *runner) run(args ...string) ([]byte, *bdFailure) {
	if r.s.container {
		return r.container(args)
	}
	// The folder that was judged, where the entry has settings: the request's path may lead elsewhere by now.
	if r.s.dir != "" {
		return hostBD(r.s.dir, args)
	}
	return hostBD(r.scope, args)
}

func hostBD(scope string, args []string) ([]byte, *bdFailure) {
	path, err := exec.LookPath("bd")
	if err != nil {
		return nil, &bdFailure{msg: "bd was not found on PATH", missing: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), bdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // path from LookPath("bd"); arguments are fixed by the adapter, no shell
	cmd.Dir = scope
	cmd.Env = bdEnv(scope)
	stdout := &limitWriter{max: maxBDOutput}
	stderr := &limitWriter{max: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, &bdFailure{msg: "bd did not answer within 30s"}
	case stdout.over:
		return nil, &bdFailure{msg: "bd answered more than 64 MiB"}
	case err != nil:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, &bdFailure{msg: oneLine(failureText(stderr.buf.String(), stdout.buf.Bytes()))}
		}
		return nil, &bdFailure{msg: oneLine("bd did not run: " + err.Error())}
	}
	return stdout.buf.Bytes(), nil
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
