// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func runWith(t *testing.T, in string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(strings.NewReader(in), &out, &errb)
	return code, out.String(), errb.String()
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("answer %q is not JSON: %v", s, err)
	}
	return m
}

func TestDescribe(t *testing.T) {
	code, out, errb := runWith(t, `{"version":1,"op":"describe"}`)
	if code != 0 || errb != "" {
		t.Fatalf("code %d, stderr %q", code, errb)
	}
	const want = `{"version":1,"op":"describe","versions":[1,2],"tracker":"beads","fields":["parent","depends_on","blocked_by","priority","labels","type"],"can":{"comment":true,"edit":true,"state":true,"add":true,"delete":true},"public":"unknown"}`
	if !strings.HasSuffix(out, "\n") || !reflect.DeepEqual(decode(t, out), decode(t, want)) {
		t.Errorf("got %q", out)
	}
	var got struct{ Fields []string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || !reflect.DeepEqual(got.Fields, []string{"parent", "depends_on", "blocked_by", "priority", "labels", "type"}) {
		t.Errorf("fields %v, %v", got.Fields, err)
	}
}

func TestNotJSONObject(t *testing.T) {
	for _, in := range []string{"", "  ", "hello", "[1]", `{"version":1,"op":"describe"} {}`, `{"version":`} {
		code, out, errb := runWith(t, in)
		if code != 1 || out != "" || !strings.HasPrefix(errb, "bifrost-beads:") || strings.Count(errb, "\n") != 1 || !strings.HasSuffix(errb, "\n") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", in, code, out, errb)
		}
	}
}

func TestInvalidAnswers(t *testing.T) {
	for in, want := range map[string]string{
		`{"version":3,"op":"describe"}`: "the request has version 3; this adapter speaks versions 1 and 2",
		`{"version":1,"op":"frob"}`:     "the op frob is not known",
		`{"op":"describe"}`:             "the request has version 0; this adapter speaks versions 1 and 2",
	} {
		code, out, errb := runWith(t, in)
		if code != 0 || errb != "" {
			t.Fatalf("%s: code %d, stderr %q", in, code, errb)
		}
		e, _ := decode(t, out)["error"].(map[string]any)
		if e == nil || e["kind"] != "invalid" || e["message"] != want {
			t.Errorf("%s: got %s", in, out)
		}
	}
}

func TestNoScopeRunsNoBd(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	script := "#!/bin/sh\ntouch '" + marker + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "bd"), []byte(script), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, op := range []string{"get", "list", "add", "update", "delete"} {
		for _, target := range []string{``, `,"target":{}`, `,"target":{"scope":""}`} {
			code, out, errb := runWith(t, `{"version":1,"op":"`+op+`"`+target+`}`)
			if code != 0 || errb != "" {
				t.Fatalf("%s: code %d, stderr %q", op, code, errb)
			}
			e, _ := decode(t, out)["error"].(map[string]any)
			if e == nil || e["kind"] != "invalid" || e["message"] != "the request has no target.scope" {
				t.Errorf("%s%s: got %s", op, target, out)
			}
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("bd ran")
	}
}
