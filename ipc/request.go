package ipc

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

type request struct {
	id, target, revision, offset           uint64
	method, peer, handle, operation, epoch string
}

func token(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// Decode only flat scalar envelopes. Reject case folding, duplicate fields,
// unknown parameters, nulls and numbers not exact in JavaScript.
func decode(line []byte) (request, bool) {
	var r request
	if len(line) > MaxLine || !utf8.Valid(line) {
		return r, false
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if v, err := d.Token(); err != nil || v != json.Delim('{') {
		return r, false
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || seen[key] {
			return r, false
		}
		seen[key] = true
		val, err := d.Token()
		if err != nil {
			return r, false
		}
		switch key {
		case "v", "id", "target", "revision", "offset":
			num, ok := val.(json.Number)
			if !ok {
				return r, false
			}
			n, err := strconv.ParseUint(num.String(), 10, 53)
			if err != nil || n == 0 && key != "revision" {
				return r, false
			}
			switch key {
			case "v":
				if n != Version {
					return r, false
				}
			case "id":
				r.id = n
			case "target":
				r.target = n
			case "offset":
				r.offset = n
			case "revision":
				r.revision = n
			}
		case "method", "peer", "handle", "operation", "epoch":
			s, ok := val.(string)
			if !ok {
				return r, false
			}
			switch key {
			case "method":
				r.method = s
			case "peer":
				if !token(s) {
					return r, false
				}
				r.peer = s
			case "epoch":
				if !ValidOperation(s) {
					return r, false
				}
				r.epoch = s
			case "operation":
				if !ValidOperation(s) {
					return r, false
				}
				r.operation = s
			case "handle":
				if !token(s) {
					return r, false
				}
				r.handle = s
			}
		default:
			return r, false
		}
	}
	if v, err := d.Token(); err != nil || v != json.Delim('}') || !seen["v"] || r.id == 0 {
		return r, false
	}
	if _, err := d.Token(); err != io.EOF {
		return r, false
	}
	switch r.method {
	case "storage", "resources", "session.info":
		return r, len(seen) == 3
	case "state.snapshot":
		return r, len(seen) == 3 || len(seen) == 6 && r.epoch != "" && seen["revision"] && r.offset > 0 && r.offset < MaxJobs
	case "state.watch":
		return r, len(seen) == 5 && r.epoch != "" && seen["revision"]
	case "jobs.snapshot":
		return r, len(seen) == 3 || len(seen) == 5 && seen["revision"] && r.offset > 0 && r.offset < MaxJobs
	case "jobs.watch":
		return r, len(seen) == 4 && seen["revision"]
	case "job.get", "diagnostics":
		return r, len(seen) == 4 && r.handle != ""
	case "peer.capabilities":
		return r, len(seen) == 4 && r.peer != ""
	case "cancel":
		return r, len(seen) == 4 && r.target > 0 && r.target < r.id
	default:
		verb, ok := strings.CutPrefix(r.method, "host.")
		return r, ok && token(verb) && r.peer != "" && r.handle != "" && (len(seen) == 5 || verb == "enqueue" && len(seen) == 6 && r.operation != "")
	}
}
