// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

// A sync in containers runs only with the files of .beads that are known here: what they hold is an allow list, since bd
// takes programs, servers and addresses from them.

// maxBeadsFile is far above what bd writes in config.yaml or metadata.json.
const maxBeadsFile = 64 << 10

// notRead are the files of .beads that bd would read settings from and that a sync does not run with.
var notRead = []string{".env", ".git", "redirect", "config.local.yaml", "config.json"}

// maxState is far above what Dolt writes in repo_state.json.
const maxState = 1 << 20

// The settings of config.yaml that a sync runs with, dotted, as the company's check_folder.py lists them: those of
// plainSettings with a plain word or words as their value, those of offSettings only as false. None of them starts a
// program or names an address.
var (
	plainSettings = strings.Fields("issue-prefix actor agent.profile create.require-description hierarchy.max-depth " +
		"output.title-length list.limit validation.on-create validation.on-close validation.on-sync dolt.auto-commit " +
		"import.auto prime.max-memories prime.max-memory-chars prime.disabled memories.budget-chars")
	offSettings = strings.Fields("export.auto export.git-add backup.enabled backup.git-push dolt.auto-push")
)

// plainName is a name of a database that names no path.
var plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

var (
	settingLine = regexp.MustCompile(`^([A-Za-z0-9_.-]+):(?: +(.*?))? *$`)
	plainValue  = regexp.MustCompile(`^[A-Za-z0-9_ .@+-]*$`)
)

const canChange = "; a person can change or remove it"

// checkBeads returns "", or why no sync may run.
func (r *runner) checkBeads() string {
	refuse := func(file, why string) string {
		return "nothing is synced: .beads/" + file + " " + why + canChange
	}
	for _, name := range notRead {
		if _, err := os.Lstat(filepath.Join(r.s.dir, ".beads", name)); !os.IsNotExist(err) {
			return refuse(name, "is there")
		}
	}
	for _, name := range []string{"config.yaml", "metadata.json"} {
		data, there, ok := readBeadsFile(filepath.Join(r.s.dir, ".beads", name), maxBeadsFile)
		why := ""
		switch {
		case name == "metadata.json" && !there:
			why = "is not there"
		case !there:
		case !ok:
			why = "cannot be read"
		case name == "config.yaml":
			why = r.judgeConfig(data)
		default:
			why = judgeMetadata(data)
		}
		if why != "" {
			return refuse(name, why)
		}
	}
	return r.checkDatabases()
}

// checkDatabases looks at every folder below .beads/embeddeddolt, whichever of them bd opens: a database's own Dolt
// settings, <db>/.dolt/config.json, are empty, and no database has the name of the git cache.
func (r *runner) checkDatabases() string {
	found := ""
	err := filepath.WalkDir(filepath.Join(r.s.dir, ".beads", "embeddeddolt"), func(path string, d fs.DirEntry, err error) error {
		rel := printable(strings.TrimPrefix(path, r.s.dir+string(filepath.Separator)))
		inDolt := filepath.Base(filepath.Dir(path)) == ".dolt"
		switch {
		case errors.Is(err, fs.ErrNotExist): // Dolt removes files of its own as it runs
			return nil
		case err != nil:
			found = "nothing is synced: " + rel + " cannot be read" + canChange
		case d.Name() == cacheName && !inDolt:
			found = "nothing is synced: " + rel + " is a database with the name of the git cache; a person can rename it"
		case d.Name() == cacheName && d.IsDir():
			return fs.SkipDir // checkFiles looks at the cache
		case d.Name() == "config.json" && inDolt:
			if why := judgeDoltConfig(path); why != "" {
				found = "nothing is synced: " + rel + " " + why + canChange
			}
		}
		if found != "" {
			return fs.SkipAll
		}
		return nil
	})
	if found == "" && err != nil {
		return "nothing is synced: .beads/embeddeddolt cannot be read" + canChange
	}
	return found
}

// judgeDoltConfig returns "", or what a database's own Dolt settings do: they can name a host.
func judgeDoltConfig(path string) string {
	data, there, ok := readBeadsFile(path, maxBeadsFile)
	switch {
	case !there:
		return ""
	case !ok:
		return "cannot be read"
	}
	v, err := decodeOnce(data)
	keys, isObject := v.(map[string]any)
	switch {
	case errors.Is(err, errTwice):
		return "has a key twice"
	case err != nil || !isObject:
		return "cannot be read"
	case len(keys) > 0:
		return "sets " + printable(slices.Sorted(maps.Keys(keys))[0])
	}
	return ""
}

// checkState reads the list of remotes that each database keeps in <db>/.dolt/repo_state.json, where the settings name
// a remote: origin at that address, and no other. It returns "", or why no sync may run.
func (r *runner) checkState() string {
	if r.s.remote == "" {
		return ""
	}
	base := filepath.Join(r.dir(), ".beads", "embeddeddolt")
	databases, err := os.ReadDir(base)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case err != nil:
		return "nothing is synced: .beads/embeddeddolt cannot be read" + canChange
	}
	for _, db := range databases {
		if !db.IsDir() {
			continue
		}
		data, there, ok := readBeadsFile(filepath.Join(base, db.Name(), ".dolt", "repo_state.json"), maxState)
		if !there || (ok && r.onlyOrigin(data)) {
			continue
		}
		return "nothing is synced: .beads/embeddeddolt/" + printable(db.Name()) + "/.dolt/repo_state.json does not have " +
			"exactly the remote origin at the address that the setting remote names; a person can correct the remotes " +
			"with bd dolt remote"
	}
	return ""
}

func (r *runner) onlyOrigin(data []byte) bool {
	v, err := decodeOnce(data)
	state, ok := v.(map[string]any)
	if err != nil || !ok || !exactKeys(state, "head", "remotes", "backups", "branches") {
		return false
	}
	// The names of remotes, backups and branches are the person's; only the fields of each have one spelling.
	for part, fields := range map[string][]string{
		"remotes":  {"name", "url", "fetch_specs", "params"},
		"backups":  {"name", "url", "fetch_specs", "params"},
		"branches": {"head", "remote"},
	} {
		entries, _ := state[part].(map[string]any)
		for _, entry := range entries {
			if !exactKeys(entry, fields...) {
				return false
			}
		}
	}
	remotes, _ := state["remotes"].(map[string]any)
	origin, _ := remotes["origin"].(map[string]any)
	return len(remotes) == 1 && origin["url"] == r.s.remote
}

// readBeadsFile reads a regular file of at most limit bytes, and follows no link.
func readBeadsFile(path string, limit int64) (data []byte, there, ok bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // below the scope folder
	if err != nil {
		return nil, !os.IsNotExist(err), false
	}
	defer func() { _ = f.Close() }()
	// A pipe with no writer would read as an empty file.
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, true, false
	}
	data, err = io.ReadAll(io.LimitReader(f, limit+1))
	return data, true, err == nil && int64(len(data)) <= limit
}

// judgeConfig reads config.yaml line by line, and takes only the forms that have one meaning: a comment, a section,
// and a setting of the lists above or the remote of the setting remote. It returns "", or what the file does.
func (r *runner) judgeConfig(data []byte) string {
	text := string(data)
	// YAML ends a line at more characters than a line feed.
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(c rune) bool {
		return c != '\n' && c != '\t' && (isControl(c) || c == 0xfeff)
	}) {
		return "holds a character that a sync does not read"
	}
	listed := slices.Concat(plainSettings, offSettings, []string{"sync.remote"})
	section := ""
	for _, line := range strings.Split(text, "\n") {
		bare := strings.Trim(line, " \t")
		if bare == "" || strings.HasPrefix(bare, "#") {
			continue
		}
		nested := line[0] == ' ' || line[0] == '\t'
		match := settingLine.FindStringSubmatch(bare)
		if match == nil || (nested && section == "") {
			return "holds a line that is no setting"
		}
		key, value := match[1], match[2]
		if nested {
			key = section + "." + key
		} else {
			section = ""
			if value == "" && slices.ContainsFunc(listed, func(s string) bool { return strings.HasPrefix(s, key+".") }) {
				section = key
				continue
			}
		}
		word := unquoted(value)
		switch {
		case key == "sync.remote":
			// bootstrap writes the address as a JSON string, which is a double-quoted text of YAML with the same escapes.
			var decoded string
			if strings.HasPrefix(value, `"`) && json.Unmarshal([]byte(value), &decoded) == nil {
				word = decoded
			}
			if r.s.remote == "" || word != r.s.remote {
				return "sets sync.remote"
			}
		case slices.Contains(offSettings, key):
			if word != "false" {
				return "sets " + printable(key)
			}
		case !slices.Contains(plainSettings, key) || value == "" || !plainValue.MatchString(word):
			return "sets " + printable(key)
		}
	}
	return ""
}

func unquoted(value string) string {
	for _, q := range []string{`"`, "'"} {
		if len(value) > 1 && strings.HasPrefix(value, q) && strings.HasSuffix(value, q) {
			return value[1 : len(value)-1]
		}
	}
	return value
}

// judgeMetadata takes the keys of metadata.json of a database that bd opens itself, in the folder. It returns "", or
// what the file does.
func judgeMetadata(data []byte) string {
	v, err := decodeOnce(data)
	if errors.Is(err, errTwice) {
		return "has a key twice"
	}
	keys, isObject := v.(map[string]any)
	if err != nil || !isObject {
		return "cannot be read"
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		text, isText := keys[k].(string)
		_, isNumber := keys[k].(float64)
		var ok bool
		switch k {
		case "database", "dolt_database":
			ok = isText && (text == "" || (plainName.MatchString(text) && text != cacheName))
		case "backend":
			ok = isText && (text == "" || text == "dolt")
		case "dolt_mode":
			ok = isText && (text == "" || text == "embedded")
		case "project_id", "last_bd_version":
			ok = isText
		case "stale_closed_issues_days", "deletions_retention_days":
			ok = isNumber
		}
		if !ok {
			return "sets " + printable(k)
		}
	}
	return ""
}
