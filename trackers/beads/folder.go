// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"encoding/json"
	"io"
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
var notRead = []string{".env", "redirect", "config.local.yaml", "config.json"}

// plainName is a name of a database that names no path.
var plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// checkBeads returns "", or why no sync may run.
func (r *runner) checkBeads() string {
	refuse := func(file, why string) string {
		return "nothing is synced: .beads/" + file + " " + why + "; a person can change or remove it"
	}
	for _, name := range notRead {
		if _, err := os.Lstat(filepath.Join(r.s.dir, ".beads", name)); !os.IsNotExist(err) {
			return refuse(name, "is there")
		}
	}
	for _, name := range []string{"config.yaml", "metadata.json"} {
		data, there, ok := readBeadsFile(filepath.Join(r.s.dir, ".beads", name))
		switch {
		case name == "metadata.json" && !there:
			return refuse(name, "is not there")
		case !there:
		case !ok:
			return refuse(name, "cannot be read")
		case name == "config.yaml":
			if why := r.judgeConfig(data); why != "" {
				return refuse(name, why)
			}
		default:
			db, why := judgeMetadata(data)
			if why != "" {
				return refuse(name, why)
			}
			if why := r.checkDoltConfig(db); why != "" {
				return why
			}
		}
	}
	return ""
}

// checkDoltConfig reads <db>/.dolt/config.json, the database's own Dolt settings, which hold metrics.host when a pull
// has run: a sync never reads a value from it. It returns "", or why no sync may run.
func (r *runner) checkDoltConfig(db string) string {
	path := filepath.Join(".beads", "embeddeddolt", db, ".dolt", "config.json")
	data, there, ok := readBeadsFile(filepath.Join(r.s.dir, path))
	switch {
	case !there:
		return ""
	case !ok:
		return "nothing is synced: " + path + " cannot be read; a person can change or remove it"
	}
	var keys map[string]any
	if json.Unmarshal(data, &keys) != nil {
		return "nothing is synced: " + path + " cannot be read; a person can change or remove it"
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	slices.Sort(names)
	if len(names) > 0 {
		return "nothing is synced: " + path + " sets " + printable(names[0]) + "; a person can change or remove it"
	}
	return ""
}

func readBeadsFile(path string) (data []byte, there, ok bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // below the scope folder
	if err != nil {
		return nil, !os.IsNotExist(err), false
	}
	defer func() { _ = f.Close() }()
	data, err = io.ReadAll(io.LimitReader(f, maxBeadsFile+1))
	return data, true, err == nil && len(data) <= maxBeadsFile
}

// judgeConfig reads config.yaml line by line, and takes only the forms that have one meaning: a comment, the remote of
// the setting remote, and the prefix of the items. It returns "", or what the file does.
func (r *runner) judgeConfig(data []byte) string {
	text := string(data)
	// YAML ends a line at more characters than a line feed.
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(c rune) bool {
		return c != '\n' && c != '\t' && (isControl(c) || c == 0x2028 || c == 0x2029 || c == 0xfeff)
	}) {
		return "holds a character that a sync does not read"
	}
	section := ""
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, found := strings.Cut(trimmed, ":")
		if !found || !plainName.MatchString(key) || value != "" && value[0] != ' ' {
			return "holds a line that is no setting"
		}
		value = unquoted(strings.TrimSpace(value))
		nested := line != strings.TrimLeft(line, " \t")
		if !nested {
			section = ""
		}
		switch {
		case !nested && key == "sync" && value == "":
			section = key
		case !nested && key == "sync.remote", section == "sync" && key == "remote":
			if r.s.remote == "" || value != r.s.remote {
				return "sets sync.remote"
			}
		case !nested && key == "issue-prefix" && (value == "" || plainName.MatchString(value)):
		default:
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

// judgeMetadata takes the keys of metadata.json of a database that bd opens itself, in the folder. It returns the
// database's name (for checkDoltConfig) and "", or "" and what the file does.
func judgeMetadata(data []byte) (db, why string) {
	var keys map[string]any
	if json.Unmarshal(data, &keys) != nil || keys == nil {
		return "", "cannot be read"
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	slices.Sort(names)
	db = "data"
	for _, k := range names {
		text, isText := keys[k].(string)
		_, isNumber := keys[k].(float64)
		var ok bool
		switch k {
		case "database", "dolt_database":
			ok = isText && (text == "" || (plainName.MatchString(text) && text != cacheName))
			if ok && text != "" {
				db = text
			}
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
			return "", "sets " + printable(k)
		}
	}
	return db, ""
}
