// SPDX-License-Identifier: AGPL-3.0-only

// Command fakebd is a stand-in for bd in tests: its database is one JSON file.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	switch args[0] {
	case "show":
		return show(db, args[1:])
	case "list":
		return list(db, args[1:])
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
