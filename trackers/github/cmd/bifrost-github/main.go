// SPDX-License-Identifier: AGPL-3.0-only

// Command bifrost-github is the tracker adapter for github.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ouroboric-dev/bifrost/trackers/github"
	"github.com/ouroboric-dev/gungnir"
)

const maxRequest = 16 << 20

func main() {
	os.Exit(run(os.Stdin, os.Stdout, os.Stderr))
}

func run(stdin io.Reader, stdout, stderr io.Writer) int {
	req, err := readRequest(stdin)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bifrost-github: the request does not parse as one JSON object: %v\n", flatten(err.Error()))
		return 1
	}
	out, err := github.Encode(github.Handle(req, os.Getenv(gungnir.TrackerTokenEnv)))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bifrost-github: the answer does not encode: %v\n", flatten(err.Error()))
		return 1
	}
	if _, err := stdout.Write(append(out, '\n')); err != nil {
		_, _ = fmt.Fprintf(stderr, "bifrost-github: the answer was not written: %v\n", flatten(err.Error()))
		return 1
	}
	return 0
}

func readRequest(r io.Reader) (gungnir.TrackerRequest, error) {
	var req gungnir.TrackerRequest
	data, err := io.ReadAll(io.LimitReader(r, maxRequest+1))
	if err != nil {
		return req, err
	}
	if len(data) > maxRequest {
		return req, errors.New("more than 16 MiB")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return req, errors.New("not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, errors.New("a second value follows the first")
	}
	return req, nil
}

// flatten keeps a message on one line.
func flatten(s string) string {
	return strings.ReplaceAll(s, "\n", " ")
}
