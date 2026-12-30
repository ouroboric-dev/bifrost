// SPDX-License-Identifier: AGPL-3.0-only

// Command fakebd is a stand-in for bd in tests: its database is one JSON file. Where bd 1.4.2 behaves in a way
// that matters to the adapter (the shape of show, errors on stdout, partial ids), it behaves the same.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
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

type remote struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SQLURL string `json:"sql_url"`
}

// step is how "dolt pull" or "dolt push" behaves: what it prints ("Pull complete." or "Push complete." when nothing is
// said and the code is 0), its exit code, how long it waits, and what a pull brings.
type step struct {
	Say    string  `json:"say,omitempty"`
	Code   int     `json:"code,omitempty"`
	Wait   string  `json:"wait,omitempty"`
	Brings []issue `json:"brings,omitempty"`
}

type issue struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Design      string    `json:"design,omitempty"`
	Acceptance  string    `json:"acceptance_criteria,omitempty"`
	Status      string    `json:"status"`
	Priority    *int      `json:"priority,omitempty"`
	Labels      []string  `json:"labels,omitempty"`
	IssueType   string    `json:"issue_type,omitempty"`
	Parent      string    `json:"parent,omitempty"`
	Deps        []dep     `json:"dependencies,omitempty"`
	ExternalRef string    `json:"external_ref,omitempty"`
	Comments    []comment `json:"comments,omitempty"`
}

type database struct {
	// Plain answers a command line with no --json by printing it, as a person's command would print.
	Plain          bool     `json:"plain,omitempty"`
	Next           int      `json:"next"`
	CustomStatuses []string `json:"custom_statuses"`
	RefuseStatus   bool     `json:"refuse_status"`
	RefuseComments bool     `json:"refuse_comments"`
	Issues         []issue  `json:"issues"`

	Remotes    []remote          `json:"remotes,omitempty"`
	RemoteList string            `json:"remote_list,omitempty"`
	Pull       step              `json:"pull,omitempty"`
	Push       step              `json:"push,omitempty"`
	Waits      map[string]string `json:"waits,omitempty"` // by command: how long it waits before it does anything
	Sent       []issue           `json:"sent,omitempty"`  // the issues as the last good push found them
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
		"sock":      os.Getenv("SSH_AUTH_SOCK"),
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

// bootstrap makes a database in BEADS_DIR whose remote is the one that config.yaml names, as bd bootstrap does. The file
// bootstrap beside the program makes it "fail" with code 1, or end with code 0 and no metadata.json when it says "empty".
func bootstrap() int {
	self, err := os.Executable()
	if err != nil {
		return fail(1, "Error: %v", err)
	}
	how, _ := os.ReadFile(filepath.Join(filepath.Dir(self), "bootstrap")) //nolint:gosec // written by the test
	dir := os.Getenv("BEADS_DIR")
	config, err := os.ReadFile(filepath.Join(dir, "config.yaml")) //nolint:gosec // the folder the test gave
	if err != nil {
		return fail(1, "Error: no config")
	}
	var url string
	_, quoted, ok := strings.Cut(strings.TrimSpace(string(config)), "sync:\n  remote: ")
	if !ok || json.Unmarshal([]byte(quoted), &url) != nil {
		return fail(1, "Error: the config does not parse")
	}
	// What a clone that stopped half way leaves.
	if err := os.WriteFile(filepath.Join(dir, "partial"), nil, 0o600); err != nil {
		return fail(1, "Error: %v", err)
	}
	if string(how) == "fail" {
		return fail(1, "Error: could not clone")
	}
	// "write FILE" leaves a file in the copy, and "remote" gives it another remote.
	if name, ok := strings.CutPrefix(string(how), "write "); ok {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fail(1, "Error: %v", err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			return fail(1, "Error: %v", err)
		}
	}
	if string(how) == "remote" {
		url += "x"
	}
	if code := save(filepath.Join(dir, "fakebd.json"), database{Next: 1, Remotes: []remote{{Name: "origin", URL: url}}}); code != 0 {
		return code
	}
	if string(how) != "empty" {
		if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte("{}"), 0o600); err != nil {
			return fail(1, "Error: %v", err)
		}
	}
	return 0
}

func run(args []string) int {
	if slices.Equal(args, []string{"bootstrap", "--yes"}) {
		return bootstrap()
	}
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
	// An argument that asks for standard input: it is printed, and nothing else is done.
	if slices.ContainsFunc(args, func(a string) bool { return a == "-" || a == "--stdin" || strings.HasSuffix(a, "=-") }) {
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			return fail(1, "Error: %v", err)
		}
		return 0
	}
	if len(args) == 2 && args[0] == "dolt" {
		return syncStep(dbPath, db, args[1])
	}
	if len(args) > 1 && args[0] == "--json" {
		wait(db.Waits[args[1]])
	}
	if len(args) == 0 || args[0] != "--json" {
		if db.Plain {
			fmt.Println(strings.Join(args, " "))
			return 0
		}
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
	// show, update and the listing of comments take a partial id; a comment write refuses one, and delete takes only
	// the hash without the prefix.
	if len(args) > 1 && (args[0] == "show" || args[0] == "update" || (args[0] == "comments" && args[1] != "add")) {
		args[1] = resolve(db, args[1])
	}
	if len(args) > 1 && args[0] == "delete" {
		for _, is := range db.Issues {
			if _, hash, _ := strings.Cut(is.ID, "-"); hash == args[1] {
				args[1] = is.ID
			}
		}
	}
	if len(args) == 3 && args[0] == "dolt" && args[1] == "remote" && args[2] == "list" {
		if db.RemoteList != "" {
			fmt.Println(db.RemoteList)
			return 0
		}
		listed := append([]remote{}, db.Remotes...)
		for i := range listed {
			if listed[i].SQLURL == "" {
				listed[i].SQLURL = listed[i].URL
			}
		}
		out, err := json.Marshal(listed)
		if err != nil {
			return fail(1, "Error: %v", err)
		}
		fmt.Println(string(out))
		return 0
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

// wait sleeps, and ends at once when the parent is gone: a test that cut its caller off leaves nothing running.
func wait(s string) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return
	}
	parent := os.Getppid()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if os.Getppid() != parent {
			os.Exit(1)
		}
	}
}

func syncStep(dbPath string, db database, name string) int {
	s, done := db.Pull, "Pull complete."
	if name == "push" {
		s, done = db.Push, "Push complete."
	}
	wait(s.Wait)
	if s.Code != 0 {
		return fail(s.Code, "%s", s.Say)
	}
	if s.Say != "" {
		fmt.Println(s.Say)
		return 0
	}
	// Read again: a test may have changed the database while this waited.
	raw, err := os.ReadFile(dbPath) //nolint:gosec // the fake bd reads the database it was pointed at, by design
	if err != nil || json.Unmarshal(raw, &db) != nil {
		return fail(1, "Error: the database does not parse")
	}
	if name == "push" {
		db.Sent = slices.Clone(db.Issues)
	} else {
		db.Issues, db.Pull.Brings = append(db.Issues, s.Brings...), nil
	}
	if code := save(dbPath, db); code != 0 {
		return code
	}
	fmt.Println(done)
	return 0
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
		fmt.Println(string(shown(is)))
		return 0
	}
	return fail(1, "Error: no issue found matching %q", args[0])
}

// shown is an issue as show prints it: each dependency is the issue it points at, with the type beside its id.
func shown(is issue) []byte {
	deps := []map[string]string{}
	for _, d := range is.Deps {
		deps = append(deps, map[string]string{"id": d.DependsOnID, "dependency_type": d.Type})
	}
	is.Deps = nil
	data, _ := json.Marshal(is)
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	if len(deps) > 0 {
		m["dependencies"] = deps
	}
	out, _ := json.Marshal([]any{m})
	return out
}

// resolve gives the whole id for a partial one, as bd does: the start of an id, or its hash without the prefix.
func resolve(db database, id string) string {
	found := []string{}
	for _, is := range db.Issues {
		if is.ID == id {
			return id
		}
		_, hash, _ := strings.Cut(is.ID, "-")
		if strings.HasPrefix(is.ID, id) || hash == id {
			found = append(found, is.ID)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	if len(found) > 1 {
		fmt.Fprintf(os.Stderr, "Error fetching %s: ambiguous issue ID: %q matches %d issues\n", id, id, len(found))
		os.Exit(1)
	}
	return id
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
	var depIDs []string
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
		case "--design":
			is.Design = val
		case "--acceptance":
			is.Acceptance = val
		case "--external-ref":
			is.ExternalRef = val
		case "--labels":
			is.Labels = strings.Split(val, ",")
		case "--type":
			is.IssueType = val
		case "--parent":
			is.Parent = val
		case "--deps":
			// As bd 1.4.2: 'blocked-by:id', 'depends-on:id' and a bare id all make this
			// issue depend on id, stored as a dependency of type "blocks".
			kind, id, hasKind := strings.Cut(val, ":")
			switch {
			case !hasKind:
				id = kind // a bare id
			case kind == "blocked-by" || kind == "depends-on":
				// as above
			default:
				return fail(2, "fakebd: create: unknown dependency type %q", kind)
			}
			depIDs = append(depIDs, id)
		default:
			return fail(2, "fakebd: create: unknown flag %s", name)
		}
	}
	is.ID = "bd-" + strconv.Itoa(db.Next)
	for _, id := range depIDs {
		is.Deps = append(is.Deps, dep{IssueID: is.ID, DependsOnID: id, Type: "blocks"})
	}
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
		// bd says this one on standard output, as JSON, and nothing on standard error.
		out, _ := json.Marshal(map[string]any{"error": fmt.Sprintf("invalid status %q", *status), "schema_version": 1})
		fmt.Println(string(out))
		return 1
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
