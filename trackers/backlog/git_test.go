// SPDX-License-Identifier: AGPL-3.0-only

package backlog

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...) //nolint:gosec // test arguments
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestNoGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on the path")
	}
	bin := buildProgram(t)
	dir := t.TempDir()
	data, err := os.ReadFile("testdata/handwritten.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backlog.md"), data, 0o600); err != nil { //nolint:gosec // temporary folder
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", "backlog.md")
	git(t, dir, "commit", "-q", "-m", "start")
	head := git(t, dir, "rev-parse", "HEAD")
	if s := git(t, dir, "status", "--porcelain"); s != "" {
		t.Fatalf("status before = %q", s)
	}

	target := &gungnir.TrackerTarget{Scope: dir}
	reqs := []gungnir.TrackerRequest{
		{Op: gungnir.TrackerOpDescribe, Target: target},
		{Op: gungnir.TrackerOpGet, Key: "B-001", Target: target},
		{Op: gungnir.TrackerOpList, Target: target},
		{Op: gungnir.TrackerOpAdd, Title: "new", State: "ready", Target: target},
		{Op: gungnir.TrackerOpUpdate, Key: "B-001", Title: "renamed", Target: target},
		{Op: gungnir.TrackerOpUpdate, Key: "B-001", State: "active", Target: target},
		{Op: gungnir.TrackerOpUpdate, Key: "B-001", Comment: "a note", Target: target},
		{Op: gungnir.TrackerOpDelete, Key: "B-002", Target: target},
	}
	for _, req := range reqs {
		req.Version = 1
		in, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin) //nolint:gosec // the program this test built
		cmd.Stdin = bytes.NewReader(in)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v", req.Op, err)
		}
		var ans gungnir.TrackerAnswer
		if err := json.Unmarshal(out.Bytes(), &ans); err != nil || ans.Error != nil {
			t.Fatalf("%s: answer %s, %v", req.Op, out.String(), err)
		}
		if got := git(t, dir, "rev-parse", "HEAD"); got != head {
			t.Fatalf("after %s HEAD = %q, want %q", req.Op, got, head)
		}
		if s := strings.TrimRight(git(t, dir, "status", "--porcelain"), "\n"); s != "" && s != " M backlog.md" {
			t.Fatalf("after %s status = %q", req.Op, s)
		}
	}
	if s := strings.TrimRight(git(t, dir, "status", "--porcelain"), "\n"); s != " M backlog.md" {
		t.Fatalf("status = %q, want  M backlog.md", s)
	}
}

func TestNoExec(t *testing.T) {
	seen := 0
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		seen++
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if imp.Path.Value == `"os/exec"` {
				t.Errorf("%s imports os/exec", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no non-test file was found")
	}
}
