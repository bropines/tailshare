package mcp

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

type request struct {
	id     any
	method string
	params rawFields
}

type rawFields map[string]json.RawMessage

func fields(raw []byte) rawFields {
	var f rawFields
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	return f
}

func text(raw []byte) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

func requestID(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		// Reject malformed surrogate escapes folded to U+FFFD by encoding/json.
		if s := text(raw); len(s) <= 128 && !strings.ContainsRune(s, utf8.RuneError) {
			return s
		}
	} else if n, err := strconv.ParseInt(string(raw), 10, 54); err == nil && n != -(1<<53) {
		return n
	}
	return nil
}

// Check every object, including nested arguments, before using RawMessage.
// The standard struct decoder accepts duplicate and case-insensitive keys.
func unique(d *json.Decoder, depth int) bool {
	if depth > 16 {
		return false
	}
	v, err := d.Token()
	if err != nil {
		return false
	}
	switch v {
	case json.Delim('{'):
		keys := map[string]bool{}
		for d.More() {
			k, err := d.Token()
			key, ok := k.(string)
			if err != nil || !ok || keys[key] {
				return false
			}
			keys[key] = true
			if !unique(d, depth+1) {
				return false
			}
		}
	case json.Delim('['):
		for d.More() {
			if !unique(d, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err = d.Token()
	return err == nil
}

func decode(line []byte) (request, *rpcError) {
	var r request
	if !utf8.Valid(line) || !json.Valid(line) {
		return r, parseError
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if !unique(d, 0) {
		return r, invalidRequest
	}
	f := fields(line)
	for k := range f {
		switch k {
		case "jsonrpc", "id", "method", "params":
		default:
			return r, invalidRequest
		}
	}
	r.method = text(f["method"])
	if text(f["jsonrpc"]) != "2.0" || r.method == "" {
		return r, invalidRequest
	}
	if raw := f["id"]; raw != nil {
		r.id = requestID(raw)
		if r.id == nil {
			return r, invalidRequest
		}
	}
	if raw := f["params"]; raw != nil {
		r.params = fields(raw)
		if r.params == nil {
			return r, invalidRequest
		}
	}
	return r, nil
}
