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

func TestRunDescribe(t *testing.T) {
	for _, in := range []string{
		`{"version":1,"op":"describe"}`,
		`{"version":1,"op":"describe","target":{"scope":"/nowhere"}}`,
	} {
		code, out, errb := runWith(t, in)
		if code != 0 || errb != "" {
			t.Fatalf("%s: code %d, stderr %q", in, code, errb)
		}
		const want = `{"version":1,"op":"describe","versions":[1],"tracker":"backlog.md","fields":[],"can":{"comment":true,"edit":true,"state":true,"add":true,"delete":true},"public":"unknown"}` + "\n"
		if !strings.HasSuffix(out, "\n") || !reflect.DeepEqual(decode(t, out), decode(t, want)) {
			t.Errorf("%s: got %q", in, out)
		}
	}
}

func TestRunRefusesABadRequest(t *testing.T) {
	for in, word := range map[string]string{
		`{"version":2,"op":"describe"}`: "2",
		`{"version":1,"op":"frob"}`:     "frob",
	} {
		code, out, errb := runWith(t, in)
		if code != 0 || errb != "" {
			t.Fatalf("%s: code %d, stderr %q", in, code, errb)
		}
		m := decode(t, out)
		e, _ := m["error"].(map[string]any)
		if e == nil || e["kind"] != "invalid" || !strings.Contains(e["message"].(string), word) {
			t.Errorf("%s: got %s", in, out)
		}
	}
}

func TestRunUnsupportedOps(t *testing.T) {
	scope := t.TempDir()
	if err := os.WriteFile(filepath.Join(scope, "backlog.md"), []byte("# Backlog\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"add", "update", "delete"} {
		code, out, _ := runWith(t, `{"version":1,"op":"`+op+`","target":{"scope":"`+scope+`"}}`)
		m := decode(t, out)
		e, _ := m["error"].(map[string]any)
		if code != 0 || e == nil || e["kind"] != "unsupported" || e["message"] != op+" is not built yet" {
			t.Errorf("%s: code %d, got %s", op, code, out)
		}
	}
}

func TestRunEmptyOpIsInvalid(t *testing.T) {
	_, out, _ := runWith(t, `{"version":1}`)
	if !strings.Contains(out, `op \"\" is not one of describe, get, list, add, update, delete`) {
		t.Errorf("got %s", out)
	}
}

func TestRunVersionComesFirst(t *testing.T) {
	_, out, _ := runWith(t, `{"version":3,"op":"frob"}`)
	if !strings.Contains(out, "version 3 is not supported; this adapter speaks version 1") {
		t.Errorf("got %s", out)
	}
}

func TestRunNotOneJSONObject(t *testing.T) {
	big := `{"version":1,"op":"describe","key":"` + strings.Repeat("a", 16<<20) + `"}`
	for name, in := range map[string]string{
		"not json": "not json", "array": "[1]", "empty": "", "null": "null",
		"two values": `{"version":1,"op":"describe"} {}`, "too big": big,
	} {
		code, out, errb := runWith(t, in)
		if code != 1 || out != "" || strings.Count(errb, "\n") != 1 ||
			!strings.HasPrefix(errb, "bifrost-backlog: the request does not parse as one JSON object: ") {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, out, errb)
		}
	}
}
