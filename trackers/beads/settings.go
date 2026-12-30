// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// settings is what an entry of the operator's config tells the adapter about how to run bd.
type settings struct {
	container          bool
	image, name, actor string
	sync               bool
	pullAfter          time.Duration
	remote, socket     string
	fingerprint        string
	auth               string   // how a sync reaches the remote: ssh-agent, creds, env or none
	creds              string   // the absolute path of the folder that holds the credentials, for auth: creds
	env                []string // the names of the variables that hold the credentials, for auth: env
	dir                string   // the scope folder with its links resolved, when the entry has settings
}

const (
	defaultName      = "bifrost-beads"
	defaultActor     = "agent"
	defaultPullAfter = 5 * time.Minute
)

var (
	settingNames = []string{"run", "image", "name", "actor", "sync", "remote", "pull_after", "socket", "fingerprint", "auth", "creds", "env"}
	namePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	printPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	envPattern   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
)

// What a setting that is missing takes.
var takes = map[string]string{
	"image":       "the image that holds bd",
	"remote":      "the address of the one remote",
	"socket":      "the absolute path of the SSH agent's socket",
	"fingerprint": "the fingerprint of the one key that the agent may hold",
	"creds":       "the absolute path of the folder that holds the credentials",
	"env":         "the names of the variables that hold the credentials, comma-separated",
}

// parseSettings reads the settings of an entry for the scope folder scope. It refuses a setting or a place that the
// adapter does not take, before any program runs. No refusal prints a value of a setting: a remote may hold a password.
func parseSettings(scope string, in map[string]string) (settings, error) {
	var s settings
	for _, k := range slices.Sorted(maps.Keys(in)) {
		if !slices.Contains(settingNames, k) {
			return s, fmt.Errorf("the setting %q is not known; the settings are %s and %s", k,
				strings.Join(settingNames[:len(settingNames)-1], ", "), settingNames[len(settingNames)-1])
		}
	}
	// Whatever ygg or a schema checked before: no control character becomes an argument or a variable of a program.
	for _, k := range settingNames {
		if strings.ContainsFunc(in[k], isControl) {
			return s, fmt.Errorf("the setting %s takes a value with no control character", k)
		}
	}
	if err := s.parseRun(in); err != nil {
		return s, err
	}
	if err := s.parseSync(in); err != nil {
		return s, err
	}
	if len(in) == 0 {
		return s, nil
	}
	return s, s.judgePlaces(scope)
}

// isControl reports a control character, U+0000 to U+001F or U+007F to U+009F, or a line or paragraph separator.
func isControl(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

func missing(name string) error {
	return fmt.Errorf("the setting %s is missing; it takes %s", name, takes[name])
}

func (s *settings) parseRun(in map[string]string) error {
	if v, ok := in["run"]; ok {
		if v != "host" && v != "container" {
			return errors.New("the setting run takes host or container")
		}
		s.container = v == "container"
	}
	if !s.container {
		for _, k := range []string{"image", "name", "actor", "fingerprint"} {
			if _, ok := in[k]; ok {
				return fmt.Errorf("the setting %s takes a value only with run: container", k)
			}
		}
		return nil
	}
	image, ok := in["image"]
	if !ok {
		return missing("image")
	}
	if image == "" || strings.HasPrefix(image, "-") {
		return errors.New("the setting image takes the name of an image, which does not start with -")
	}
	s.image, s.name, s.actor = image, defaultName, defaultActor
	if v, ok := in["name"]; ok {
		if !namePattern.MatchString(v) {
			return errors.New("the setting name takes lowercase letters, digits, ., _ and -, a letter or digit first")
		}
		s.name = v
	}
	if v, ok := in["actor"]; ok {
		if strings.TrimSpace(v) == "" {
			return errors.New("the setting actor takes a name on one line")
		}
		s.actor = v
	}
	return nil
}

func (s *settings) parseSync(in map[string]string) error {
	s.sync = s.container
	if v, ok := in["sync"]; ok {
		if v != "yes" && v != "no" {
			return errors.New("the setting sync takes yes or no")
		}
		s.sync = v == "yes"
	}
	if !s.sync {
		for _, k := range []string{"remote", "pull_after", "socket", "fingerprint", "auth", "creds", "env"} {
			if _, ok := in[k]; ok {
				return fmt.Errorf("the setting %s takes a value only in an entry that syncs", k)
			}
		}
		return nil
	}
	if err := s.parseAuth(in); err != nil {
		return err
	}
	if s.container {
		required := []string{"remote"}
		switch s.auth {
		case "ssh-agent":
			required = append(required, "socket", "fingerprint")
		case "creds":
			required = append(required, "creds")
		case "env":
			required = append(required, "env")
		}
		for _, k := range required {
			if _, ok := in[k]; !ok {
				return missing(k)
			}
		}
	}
	if v, ok := in["remote"]; ok {
		// The same text in config.yaml is judged as equal to the setting, and bd, which reads it as YAML, must take no
		// other value from it: no space, quote, \ or #.
		if !strings.Contains(v, "://") || strings.ContainsFunc(v, unicode.IsSpace) || strings.ContainsAny(v, "\"'\\#") || holdsPassword(v) {
			return errors.New("the setting remote takes the address of the one remote, with :// and with no password, space, quote, \\ or # in it")
		}
		s.remote = v
	}
	s.pullAfter = defaultPullAfter
	if v, ok := in["pull_after"]; ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return errors.New("the setting pull_after takes a Go duration of zero or more, such as 5m")
		}
		s.pullAfter = d
	}
	switch s.auth {
	case "ssh-agent":
		if v, ok := in["socket"]; ok {
			if !plainPath(v) {
				return badSocket()
			}
			s.socket = v
		}
		if v, ok := in["fingerprint"]; ok {
			if !printPattern.MatchString(v) {
				return errors.New("the setting fingerprint takes the fingerprint of the key, SHA256: first, as ssh-keygen -lf prints it")
			}
			s.fingerprint = v
		}
	case "creds":
		if v, ok := in["creds"]; ok {
			if !plainPath(v) {
				return badCreds()
			}
			s.creds = v
		}
	case "env":
		if v, ok := in["env"]; ok {
			names, err := parseEnvNames(v)
			if err != nil {
				return err
			}
			s.env = names
		}
	}
	return nil
}

// parseAuth sets the way a sync reaches the remote, ssh-agent when the setting is absent, and refuses a setting that
// belongs to another way. No refusal prints a value.
func (s *settings) parseAuth(in map[string]string) error {
	s.auth = "ssh-agent"
	if v, ok := in["auth"]; ok {
		switch v {
		case "ssh-agent", "creds", "env", "none":
			s.auth = v
		default:
			return errors.New("the setting auth takes ssh-agent, creds, env or none")
		}
	}
	if s.auth == "none" && s.container {
		return errors.New("the setting auth: none takes a value only with run: host")
	}
	for _, k := range []string{"socket", "fingerprint", "creds", "env"} {
		if _, ok := in[k]; !ok {
			continue
		}
		want := ""
		switch k {
		case "socket", "fingerprint":
			want = "ssh-agent"
		case "creds":
			want = "creds"
		case "env":
			want = "env"
		}
		if s.auth != want {
			return fmt.Errorf("the setting %s takes a value only with auth: %s", k, want)
		}
	}
	return nil
}

// parseEnvNames parses the comma-separated names of the setting env. A name is a variable's name alone: no value, no
// control character, no duplicate. No refusal prints a value.
func parseEnvNames(v string) ([]string, error) {
	if strings.ContainsFunc(v, isControl) {
		return nil, errors.New("the setting env takes names with no control character")
	}
	names := strings.Split(v, ",")
	seen := map[string]bool{}
	for _, name := range names {
		if !envPattern.MatchString(name) || seen[name] {
			return nil, errors.New("the setting env takes the names of variables, comma-separated, each with an upper letter or _ first and upper letters, digits and _ after it")
		}
		seen[name] = true
	}
	return names, nil
}

// envNames returns the names of the variables that hold the credentials, as the setting env named them.
func (s settings) envNames() []string {
	return slices.Clone(s.env)
}

func badCreds() error {
	return errors.New("the setting creds takes an absolute path with no : and no line break")
}

// holdsPassword reports user:word@ in an address. It takes all that stands before the last @ for the user, so that a
// word with a / in it is found too.
func holdsPassword(address string) bool {
	if _, after, ok := strings.Cut(address, "://"); ok {
		address = after
	}
	at := strings.LastIndex(address, "@")
	return at >= 0 && strings.Contains(address[:at], ":")
}

// plainPath reports a path that podman's -v can take: absolute, with no colon and no line break.
func plainPath(path string) bool {
	return filepath.IsAbs(path) && !strings.Contains(path, ":") && !strings.ContainsFunc(path, isControl)
}

func badSocket() error {
	return errors.New("the setting socket takes an absolute path with no : and no line break")
}

// judgePlaces judges the scope folder and the socket after every link in them is resolved, and keeps the resolved
// paths, so that what is used later is what was judged.
func (s *settings) judgePlaces(scope string) error {
	bad := errors.New("target.scope takes an absolute path with no : and no line break")
	if !plainPath(scope) {
		return bad
	}
	dir, via, err := resolve(scope)
	if err != nil {
		return fmt.Errorf("%s: the scope folder's path cannot be resolved: %w", scope, err)
	}
	if !plainPath(dir) {
		return bad
	}
	s.dir = dir

	if s.socket != "" {
		socket, socketVia, err := resolve(s.socket)
		if err != nil {
			return fmt.Errorf("the socket's path cannot be resolved: %w", err)
		}
		if !plainPath(socket) {
			return badSocket()
		}
		// A link in the scope folder is one that a container can point anywhere.
		for _, p := range append(socketVia, socket) {
			if within(p, dir) {
				return errors.New("the setting socket lies inside the scope folder, which every container has")
			}
		}
		s.socket = socket
	}

	if s.creds != "" {
		creds, credsVia, err := resolve(s.creds)
		if err != nil {
			return fmt.Errorf("the creds' path cannot be resolved: %w", err)
		}
		if !plainPath(creds) {
			return badCreds()
		}
		// A link in the scope folder is one that a container can point anywhere.
		for _, p := range append(credsVia, creds) {
			if within(p, dir) {
				return errors.New("the setting creds lies inside the scope folder, which every container has")
			}
		}
		s.creds = creds
	}

	home := os.Getenv("HOME")
	noHome := errors.New("HOME is not set or is not an absolute path, so the places cannot be judged")
	if !filepath.IsAbs(home) {
		return noHome
	}
	realHome, _, err := resolve(home)
	if err != nil {
		return fmt.Errorf("the home folder's path cannot be resolved: %w", err)
	}
	if within(realHome, dir) {
		return fmt.Errorf("%s: the scope folder may not be /, the home folder or a folder above it", scope)
	}
	state, stateVia, err := resolve(filepath.Join(home, ".local", "state", "bifrost", "beads"))
	if err != nil {
		return errors.New("the state folder's path cannot be resolved: " + strings.ReplaceAll(err.Error(), home, "~"))
	}
	// As for the socket: a link in the scope folder could lead the state folder anywhere.
	if slices.ContainsFunc(append(stateVia, state), func(p string) bool { return within(p, dir) }) {
		return fmt.Errorf("%s: the scope folder may not hold the state folder ~/.local/state/bifrost/beads", scope)
	}
	// A container of such a folder could write the marks of another tracker.
	if within(dir, state) {
		return fmt.Errorf("%s: the scope folder may not lie inside the state folder ~/.local/state/bifrost/beads", scope)
	}

	if s.container {
		if err := judgeEngine(scope, dir); err != nil {
			return err
		}
		if err := judgeAgent(scope, dir); err != nil {
			return err
		}
	}

	if s.sync {
		for _, p := range append(via, dir) {
			repository, err := repositoryOf(p)
			if err != nil {
				return fmt.Errorf("%s: whether the folder lies in a repository cannot be told: %w", scope, err)
			}
			if repository != "" {
				return fmt.Errorf("%s: a tracker that syncs may only be in a folder outside every repository, and %s holds a .git: "+
					"choose another data folder", scope, printable(repository))
			}
		}
	}
	return nil
}

// judgeAgent refuses a scope folder that holds the socket of the operator's own agent, which SSH_AUTH_SOCK names: a
// container that has the folder would then have the agent.
func judgeAgent(scope, dir string) error {
	socket := os.Getenv("SSH_AUTH_SOCK")
	if socket == "" {
		return nil
	}
	socket, err := filepath.Abs(socket)
	if err != nil {
		return fmt.Errorf("the path of SSH_AUTH_SOCK cannot be resolved: %w", err)
	}
	real, via, err := resolve(socket)
	if err != nil {
		return fmt.Errorf("the path of SSH_AUTH_SOCK cannot be resolved: %w", err)
	}
	if slices.ContainsFunc(append(via, real), func(p string) bool { return within(p, dir) }) {
		return fmt.Errorf("%s: the scope folder may not hold the SSH agent's socket that SSH_AUTH_SOCK names", scope)
	}
	return nil
}

// judgeEngine refuses a scope folder that holds the engine's socket: a container that has the folder would then have
// the engine. CONTAINER_HOST names it; an engine that is not reached through a socket on this machine has none.
func judgeEngine(scope, dir string) error {
	socket := os.Getenv("CONTAINER_HOST")
	if u, err := url.Parse(socket); err == nil && u.Scheme == "unix" {
		socket = filepath.Join("/", u.Host, u.Path)
	}
	if !filepath.IsAbs(socket) {
		return nil
	}
	real, via, err := resolve(socket)
	if err != nil {
		return fmt.Errorf("the engine's socket's path cannot be resolved: %w", err)
	}
	if slices.ContainsFunc(append(via, real), func(p string) bool { return within(p, dir) }) {
		return fmt.Errorf("%s: the scope folder may not hold the engine's socket", scope)
	}
	return nil
}

// within reports that path is dir or lies below it. Both hold no link.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// maxLinks is how many links the walk of a path follows before it calls the path a loop, as Linux does.
const maxLinks = 40

// resolve walks the absolute path one name at a time and returns where it leads, a path with no link in it, and the
// folders that hold the links it followed. A part that is not there is taken as it is written: an agent's socket, say,
// is judged before the agent runs. It follows resolve of Odin's internal/credentials/place.go.
func resolve(path string) (real string, via []string, err error) {
	dir := string(filepath.Separator) // never holds a link
	names := strings.Split(path, string(filepath.Separator))
	for links := 0; len(names) > 0; {
		name := names[0]
		names = names[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		next := filepath.Join(dir, name)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			dir = next
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			dir = next
			continue
		}
		via = append(via, dir)
		if links++; links > maxLinks {
			return "", nil, &fs.PathError{Op: "open", Path: path, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", nil, err
		}
		if filepath.IsAbs(target) {
			dir = string(filepath.Separator)
		}
		names = append(strings.Split(target, string(filepath.Separator)), names...)
	}
	return dir, via, nil
}

// repositoryOf returns dir, a path with no link in it, or the folder above it that holds .git, a folder or a file; ""
// where none does. It starts no git.
func repositoryOf(dir string) (string, error) {
	for {
		switch _, err := os.Lstat(filepath.Join(dir, ".git")); {
		case err == nil:
			return dir, nil
		case !errors.Is(err, fs.ErrNotExist): // a place that cannot be told is not outside
			return "", err
		}
		if dir == filepath.Dir(dir) {
			return "", nil
		}
		dir = filepath.Dir(dir)
	}
}
