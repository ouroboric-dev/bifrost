// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var errTwice = errors.New("a key is there twice")

// decodeOnce decodes one JSON value in which no object holds a key twice: bd, a Go program, and another reader would
// else not see the same value.
func decodeOnce(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("a second value follows the first")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		object := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errors.New("a key is no text")
			}
			if _, twice := object[name]; twice {
				return nil, errTwice
			}
			if object[name], err = decodeValue(dec); err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return object, err
	case json.Delim('['):
		list := []any{}
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err = dec.Token()
		return list, err
	}
	return tok, nil
}

// exactKeys reports that no key of v, an object, differs from one of fields only in its case: Go reads such a key into
// the field too.
func exactKeys(v any, fields ...string) bool {
	object, _ := v.(map[string]any)
	for key := range object {
		for _, f := range fields {
			if key != f && strings.EqualFold(key, f) {
				return false
			}
		}
	}
	return true
}
