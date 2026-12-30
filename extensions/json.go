// SPDX-License-Identifier: BSD-3-Clause

package extensions

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"sort"
	"strings"
	"unicode/utf8"
)

// Field describes a string, integer (returned as int64), or boolean.
// Every undeclared property is forbidden, including case aliases.
type Field struct {
	Type     string `json:"type"`
	Required bool   `json:"-"`
}

const maxSafe = 1<<53 - 1

func inputSchema(fields map[string]Field) (map[string]Field, json.RawMessage, error) {
	if len(fields) > 16 {
		return nil, nil, ErrInvalid
	}
	props := make(map[string]Field, len(fields))
	required := []string{}
	for name, f := range fields {
		if !validField(name) {
			return nil, nil, ErrInvalid
		}
		switch f.Type {
		case "string", "integer", "boolean":
		default:
			return nil, nil, ErrInvalid
		}
		if f.Required {
			required = append(required, name)
		}
		props[name] = f
	}
	sort.Strings(required)
	schema, err := json.Marshal(map[string]any{"type": "object", "properties": props, "additionalProperties": false, "required": required})
	return props, schema, err
}

func validField(name string) bool {
	if len(name) == 0 || len(name) > 32 || name == "constructor" || name == "prototype" {
		return false
	}
	for i, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && (c >= '0' && c <= '9' || c == '_')) {
			return false
		}
	}
	return true
}

func parseArguments(raw json.RawMessage, fields map[string]Field) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > MaxBytes || !utf8.Valid(raw) {
		return nil, ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, ErrInvalid
	}
	args := make(map[string]any, len(fields))
	for dec.More() {
		t, err := dec.Token()
		name, ok := t.(string)
		if err != nil || !ok {
			return nil, ErrInvalid
		}
		f, known := fields[name]
		if _, exists := args[name]; exists || !known {
			return nil, ErrInvalid
		}
		v, err := dec.Token()
		if err != nil {
			return nil, ErrInvalid
		}
		switch f.Type {
		case "boolean":
			if _, ok := v.(bool); !ok {
				return nil, ErrInvalid
			}
		case "integer":
			n, ok := v.(json.Number)
			if !ok {
				return nil, ErrInvalid
			}
			i, err := n.Int64()
			if err != nil || i < -maxSafe || i > maxSafe {
				return nil, ErrInvalid
			}
			v = i
		case "string":
			s, ok := v.(string)
			if !ok || !clean(s) {
				return nil, ErrInvalid
			}
		}
		args[name] = v
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, ErrInvalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrInvalid
	}
	for name, f := range fields {
		if _, present := args[name]; !present && f.Required {
			return nil, ErrInvalid
		}
	}
	return args, nil
}

func copyRequest(r Request) Request {
	r.Arguments = maps.Clone(r.Arguments)
	return r
}

// Object results are copied and normalized so embedding them into an IPC
// JSON envelope cannot expand them beyond the application payload limit.
func object(data json.RawMessage) (json.RawMessage, error) {
	if len(data) > MaxBytes || !utf8.Valid(data) {
		return nil, ErrInvalid
	}
	data = bytes.Trim(data, " \r\n\t")
	if len(data) == 0 || data[0] != '{' {
		return nil, ErrInvalid
	}
	encoded, err := json.Marshal(data)
	if err != nil || len(encoded) > MaxBytes {
		return nil, ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	if !validJSONValue(dec, 0) {
		return nil, ErrInvalid
	}
	return encoded, nil
}

// Reject duplicate names including escaped aliases throughout a document.
// The caller checks top-level shape and trailing data separately.
func validJSONValue(d *json.Decoder, depth int) bool {
	if depth > 16 {
		return false
	}
	tok, err := d.Token()
	if err != nil {
		return false
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || !clean(name) || seen[name] || !validJSONValue(d, depth+1) {
				return false
			}
			seen[name] = true
		}
	case json.Delim('['):
		for d.More() {
			if !validJSONValue(d, depth+1) {
				return false
			}
		}
	default:
		s, ok := tok.(string)
		return !ok || !strings.ContainsRune(s, utf8.RuneError)
	}
	_, err = d.Token()
	return err == nil
}
