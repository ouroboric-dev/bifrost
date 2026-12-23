// SPDX-License-Identifier: AGPL-3.0-only

// Command fakebd is a stand-in for bd in tests: its database is one JSON file.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type dep struct {
	IssueID     string `json:"issue_id"`
	DependsOnID string `json:"depends_on_id"`
	Type        string `json:"type"`
}

type comment struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

type issue struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	Priority    *int      `json:"priority,omitempty"`
	Labels      []string  `json:"labels,omitempty"`
	Deps        []dep     `json:"dependencies,omitempty"`
	ExternalRef string    `json:"external_ref,omitempty"`
	Comments    []comment `json:"comments,omitempty"`
}

type database struct {
	Next           int      `json:"next"`
	CustomStatuses []string `json:"custom_statuses"`
	RefuseStatus   bool     `json:"refuse_status"`
	RefuseComments bool     `json:"refuse_comments"`
	Issues         []issue  `json:"issues"`
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func fail(code int, format string, a ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	return code
}

func findDB() string {
	if p := os.Getenv("BEADS_DB"); p != "" {
		return p
	}
	if d := os.Getenv("BEADS_DIR"); d != "" {
		return filepath.Join(d, "fakebd.json")
	}
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		p := filepath.Join(dir, ".beads", "fakebd.json")
		if _, err := os.Stat(p); err == nil {
			return p
		}
		up := filepath.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}

func logCall(dbPath string, args []string) {
	wd, _ := os.Getwd()
	line, err := json.Marshal(map[string]any{
		"dir":       wd,
		"beads_dir": os.Getenv("BEADS_DIR"),
		"beads_db":  os.Getenv("BEADS_DB"),
		"has_token": os.Getenv("YGG_TRACKER_TOKEN") != "",
		"args":      args,
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(filepath.Dir(dbPath), "fakebd-calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.Write(append(line, '\n'))
}

func run(args []string) int {
	dbPath := findDB()
	if dbPath == "" {
		return fail(1, "Error: no beads database found")
	}
	raw, err := os.ReadFile(dbPath) //nolint:gosec // the fake bd reads the database it was pointed at, by design
	if err != nil {
		return fail(1, "Error: no beads database found")
	}
	logCall(dbPath, args)
	var db database
	if err := json.Unmarshal(raw, &db); err != nil {
		return fail(1, "Error: the database does not parse: %v", err)
	}
	if len(args) == 0 || args[0] != "--json" {
		return fail(2, "fakebd: only --json is supported")
	}
	args = args[1:]
	if len(args) == 0 {
		return fail(2, "fakebd: unknown command ")
	}
	if args[0] == "show" || args[0] == "update" || args[0] == "comments" {
		var ok bool
		if args, ok = positionalsFirst(args); !ok {
			return fail(2, "fakebd: unknown flag, a positional argument starting with - needs --")
		}
	}
	switch args[0] {
	case "show":
		return show(db, args[1:])
	case "list":
		return list(db, args[1:])
	case "create":
		return create(dbPath, db, args[1:])
	case "update":
		return update(dbPath, db, args[1:])
	case "comments":
		return comments(dbPath, db, args[1:])
	case "delete":
		return remove(dbPath, db, args[1:])
	}
	return fail(2, "fakebd: unknown command %s", args[0])
}

func show(db database, args []string) int {
	if len(args) != 1 {
		return fail(2, "fakebd: show takes one id")
	}
	for _, is := range db.Issues {
		if is.ID != args[0] {
			continue
		}
		if is.Title == "fakebd-garbage" {
			fmt.Println("{not json")
			return 0
		}
		is.Comments = nil
		out, _ := json.Marshal([]issue{is})
		fmt.Println(string(out))
		return 0
	}
	return fail(1, "Error: no issue found matching %q", args[0])
}

func list(db database, args []string) int {
	all := false
	limit := 50
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--all":
			all = true
		case "--limit":
			i++
			if i >= len(args) {
				return fail(2, "fakebd: --limit needs a number")
			}
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return fail(2, "fakebd: bad --limit %q", args[i])
			}
			limit = n
		default:
			return fail(2, "fakebd: list: unknown flag %s", args[i])
		}
	}
	out := []issue{}
	for _, is := range db.Issues {
		if is.Title == "fakebd-garbage" {
			fmt.Println("{not json")
			return 0
		}
		if !all && is.Status == "closed" {
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		is.Comments = nil
		out = append(out, is)
	}
	data, _ := json.Marshal(out)
	fmt.Println(string(data))
	return 0
}

func save(dbPath string, db database) int {
	data, err := json.Marshal(db)
	if err != nil {
		return fail(1, "Error: %v", err)
	}
	if err := os.WriteFile(dbPath, data, 0o600); err != nil {
		return fail(1, "Error: %v", err)
	}
	return 0
}

func create(dbPath string, db database, args []string) int {
	prio := 2
	is := issue{Status: "open", Priority: &prio}
	for _, a := range args {
		name, val, ok := strings.Cut(a, "=")
		if !ok {
			return fail(2, "fakebd: create: flags take the form --flag=value, got %q", a)
		}
		switch name {
		case "--title":
			is.Title = val
		case "--description":
			is.Description = val
		case "--external-ref":
			is.ExternalRef = val
		default:
			return fail(2, "fakebd: create: unknown flag %s", name)
		}
	}
	is.ID = "bd-" + strconv.Itoa(db.Next)
	db.Next++
	db.Issues = append(db.Issues, is)
	if code := save(dbPath, db); code != 0 {
		return code
	}
	out, _ := json.Marshal(is)
	fmt.Println(string(out))
	return 0
}

// positionalsFirst mimics bd's flag parser: arguments after "--" are
// positional whatever they look like; before it, "-x" is a flag. The command
// comes first, then the positionals, then the flags; ok is false when a flag
// shows up in a command that has none.
func positionalsFirst(args []string) ([]string, bool) {
	out := []string{args[0]}
	var flags []string
	rest := args[1:]
	for i, a := range rest {
		if a == "--" {
			out = append(out, rest[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			continue
		}
		out = append(out, a)
	}
	if len(flags) > 0 && args[0] != "update" {
		return nil, false
	}
	return append(out, flags...), true
}

func update(dbPath string, db database, args []string) int {
	if len(args) < 2 {
		return fail(2, "fakebd: update takes an id and flags")
	}
	var title, desc, status *string
	for _, a := range args[1:] {
		name, val, ok := strings.Cut(a, "=")
		if !ok {
			return fail(2, "fakebd: update: flags take the form --flag=value, got %q", a)
		}
		switch name {
		case "--title":
			title = &val
		case "--description":
			desc = &val
		case "--status":
			status = &val
		default:
			return fail(2, "fakebd: update: unknown flag %s", name)
		}
	}
	if status != nil && !slices.Contains([]string{"open", "in_progress", "blocked", "deferred", "closed"}, *status) && !slices.Contains(db.CustomStatuses, *status) {
		return fail(1, "Error: invalid status %q", *status)
	}
	for i := range db.Issues {
		if db.Issues[i].ID != args[0] {
			continue
		}
		if status != nil && db.RefuseStatus {
			return fail(1, "Error: status change refused by workflow rule")
		}
		if title != nil {
			db.Issues[i].Title = *title
		}
		if desc != nil {
			db.Issues[i].Description = *desc
		}
		if status != nil {
			db.Issues[i].Status = *status
		}
		if code := save(dbPath, db); code != 0 {
			return code
		}
		out, _ := json.Marshal([]issue{db.Issues[i]})
		fmt.Println(string(out))
		return 0
	}
	return fail(1, "Error: no issue found matching %q", args[0])
}

func comments(dbPath string, db database, args []string) int {
	add := len(args) > 0 && args[0] == "add"
	if add {
		args = args[1:]
	}
	if len(args) != 1+btoi(add) {
		return fail(2, "fakebd: comments takes an id (and a text with add)")
	}
	for i := range db.Issues {
		if db.Issues[i].ID != args[0] {
			continue
		}
		if !add {
			out := db.Issues[i].Comments
			if out == nil {
				out = []comment{}
			}
			data, _ := json.Marshal(out)
			fmt.Println(string(data))
			return 0
		}
		if db.RefuseComments {
			return fail(1, "Error: database is read-only")
		}
		c := comment{ID: len(db.Issues[i].Comments) + 1, Text: args[1]}
		db.Issues[i].Comments = append(db.Issues[i].Comments, c)
		if code := save(dbPath, db); code != 0 {
			return code
		}
		data, _ := json.Marshal(c)
		fmt.Println(string(data))
		return 0
	}
	return fail(1, "Error: no issue found matching %q", args[0])
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func remove(dbPath string, db database, args []string) int {
	if len(args) < 1 {
		return fail(2, "fakebd: delete takes an id")
	}
	force := slices.Contains(args[1:], "--force")
	for i := range db.Issues {
		if db.Issues[i].ID != args[0] {
			continue
		}
		if !force {
			fmt.Printf("{\"preview\":true,\"id\":%q}\n", args[0])
			return 0
		}
		db.Issues = slices.Delete(db.Issues, i, i+1)
		if code := save(dbPath, db); code != 0 {
			return code
		}
		fmt.Printf("{\"deleted\":%q}\n", args[0])
		return 0
	}
	return fail(1, "Error: no issue found matching %q", args[0])
}
