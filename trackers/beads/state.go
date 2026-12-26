// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// state is the folder where an entry that syncs keeps what it knows of one scope folder, outside every folder that a
// container can write. It alone reads and writes these files.
type state struct{ dir string }

// flush writes what f holds to the disk; a test sets it.
var flush = (*os.File).Sync

var stateFiles = []string{"lock", "held-lock", "not-sent", "sending", "held", "last-pull", "last-sync"}

// openState makes and checks the state folder of a scope folder whose links are resolved. It follows no link below
// the state home, ~/.local/state; XDG_STATE_HOME is not read.
func openState(scope string) (_ *state, failed error) {
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return nil, errors.New("HOME is not set or is not an absolute path")
	}
	home = filepath.Clean(home)
	shown := func(path string) string { return "~" + strings.TrimPrefix(path, home) }
	// The errors of the file system name the whole path, and an answer may be read by others.
	defer func() {
		if failed != nil {
			failed = errors.New(strings.ReplaceAll(failed.Error(), home, "~"))
		}
	}()
	dir := filepath.Join(home, ".local", "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(scope))
	for _, name := range []string{"bifrost", "beads", hex.EncodeToString(sum[:])[:32]} {
		dir = filepath.Join(dir, name)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		// Each of the three is a folder of the operator's alone: whoever owns one above can swap what lies below it.
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a folder", shown(dir))
		}
		if sys, ok := info.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Getuid() {
			return nil, fmt.Errorf("%s belongs to another user", shown(dir))
		}
		if info.Mode().Perm() != 0o700 {
			if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a folder needs its x bit
				return nil, err
			}
		}
	}
	for _, name := range stateFiles {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, err
		case !info.Mode().IsRegular():
			return nil, fmt.Errorf("%s is not a regular file", shown(path))
		}
	}
	return &state{dir}, nil
}

// open opens a file of the folder, never through a link, and never waits for a pipe.
func (s *state) open(name string, flags int) (*os.File, error) {
	return os.OpenFile(filepath.Join(s.dir, name), flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
}

func (s *state) has(name string) bool {
	_, err := os.Lstat(filepath.Join(s.dir, name))
	return err == nil
}

// lock takes the lock, alone or shared as how says (LOCK_EX, LOCK_SH), waiting until end, and returns what releases it.
func (s *state) lock(end time.Time, how int) (func(), error) {
	unlock, err := s.flock("lock", end, how)
	if err == nil {
		s.sweep()
	}
	return unlock, err
}

func (s *state) flock(name string, end time.Time, how int) (func(), error) {
	f, err := s.open(name, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, fmt.Errorf("the lock cannot be taken: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB) //nolint:gosec // a descriptor
		switch {
		case err == nil:
			return func() { _ = f.Close() }, nil
		case !errors.Is(err, syscall.EWOULDBLOCK):
			_ = f.Close()
			return nil, fmt.Errorf("the lock cannot be taken: %w", err)
		case !time.Now().Before(end):
			_ = f.Close()
			return nil, errors.New("another command of the tracker is still running")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// sweep removes what a command that was killed left of a time it wrote. Only the holder of the lock writes one.
func (s *state) sweep() {
	for _, pattern := range []string{"last-pull-*", "last-sync-*"} {
		left, _ := filepath.Glob(filepath.Join(s.dir, pattern))
		for _, path := range left {
			_ = os.Remove(path)
		}
	}
}

// mark says that a change may be unsent, on the disk before it returns: the change must not outlive the mark.
func (s *state) mark() error { return s.create("not-sent") }

// hold makes held, the mark of something that writes for as long as it is open.
func (s *state) hold() error {
	unlock, err := s.flock("held-lock", time.Now().Add(holdWait), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer unlock()
	return s.create("held")
}

// holdWait is how long a hold and a release wait for each other. Each is a few writes.
const holdWait = 5 * time.Second

// release says that what held was made for has ended: the mark first, so that only a sync that begins now clears it.
func (s *state) release() error {
	unlock, err := s.flock("held-lock", time.Now().Add(holdWait), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer unlock()
	if !s.has("held") {
		return nil
	}
	if err := s.mark(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, "held")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.flushDir()
}

func (s *state) create(name string) error {
	f, err := s.open(name, os.O_CREATE|os.O_WRONLY)
	if err != nil {
		return err
	}
	err = flush(f)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return s.flushDir()
}

// flushDir writes the names that the folder holds to the disk.
func (s *state) flushDir() error {
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return flush(d)
}

// marked reports an unsent change. held, the mark of something that writes for as long as it is open, is not one.
func (s *state) marked() bool { return s.has("not-sent") || s.has("sending") }

// sending is made of not-sent right before a push, so a mark that is made while the push runs stays for the next one.
func (s *state) sending() error {
	err := os.Rename(filepath.Join(s.dir, "not-sent"), filepath.Join(s.dir, "sending"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.flushDir()
}

// sent removes sending, after a push that succeeded, and nothing else.
func (s *state) sent() error {
	err := os.Remove(filepath.Join(s.dir, "sending"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// record is the record name of a time: "" where there is none, and "?" where it holds nothing that can be read.
func (s *state) record(name string) string {
	f, err := s.open(name, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "?"
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 64))
	if text := strings.TrimSpace(string(data)); err == nil && text != "" {
		return text
	}
	return "?"
}

// writeTime writes a time to a new file that is then renamed over name.
func (s *state) writeTime(name string, at time.Time) error {
	f, err := os.CreateTemp(s.dir, name+"-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(at.UTC().Format(time.RFC3339) + "\n")
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
