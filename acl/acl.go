// SPDX-License-Identifier: BSD-3-Clause

// Package acl parses optional, restrictive local policies for TailShare.
// It does not pair devices, authenticate peers or accept transfers.
package acl

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bropines/tailshare"
)

const MaxSize = 128 << 10

type device struct {
	Pin        *string           `json:"pin,omitempty"`
	Receive    []string          `json:"receive,omitempty"`
	Send       []string          `json:"send,omitempty"`
	MaxBytes   *int64            `json:"maxBytes,omitempty"`
	Drive      map[string]string `json:"drive,omitempty"`
	Sync       map[string]string `json:"sync,omitempty"`
	WriteDrive map[string]string `json:"writeDrive,omitempty"`
	ReadDrive  bool              `json:"readDrive,omitempty"`
}

var syncName = regexp.MustCompile("^[a-zA-Z0-9_-]{1,55}$")

type config struct {
	Version int               `json:"version"`
	Default string            `json:"default"`
	Devices map[string]device `json:"devices"`
}

// Policy is immutable and safe for concurrent calls.
type Policy struct{ cfg config }

// Reject duplicate keys (including escaped aliases), nulls, unexpected
// nesting and case aliases before encoding/json matches struct fields.
func checkJSON(d *json.Decoder, depth int) error {
	if depth > 4 {
		return errors.New("invalid policy nesting")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return errors.New("null is not a permission")
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			k, ok := key.(string)
			if !ok || seen[k] || !validName(k) {
				return errors.New("invalid or duplicate policy key")
			}
			seen[k] = true
			if depth == 0 && k != "version" && k != "devices" && k != "default" {
				return fmt.Errorf("unknown policy field %q", k)
			}
			if depth == 2 {
				switch k {
				case "send", "receive", "pin", "maxBytes", "drive", "readDrive", "writeDrive", "sync":
				default:
					return fmt.Errorf("unknown device field %q", k)
				}
			}
			if err := checkJSON(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			if err := checkJSON(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}
func validName(s string) bool {
	return s != "" && len(s) <= 512 && strings.TrimSpace(s) == s && !strings.ContainsRune(s, utf8.RuneError) && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Parse checks the whole document. Never replace a failed parse with an
// unrestricted policy. Both nil and zero-value policies deny access.
func Parse(data []byte) (*Policy, error) {
	if len(data) > MaxSize || !utf8.Valid(data) {
		return nil, errors.New("invalid ACL encoding or size")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := checkJSON(d, 0); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("trailing policy data")
	}
	var c config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if c.Version != 1 || c.Devices == nil || (c.Default != "ask" && c.Default != "deny") {
		return nil, errors.New("expected version 1, default ask or deny and devices")
	}
	for id, r := range c.Devices {
		if r.Pin != nil {
			raw, err := hex.DecodeString(*r.Pin)
			if err != nil || len(raw) != 32 || *r.Pin != strings.ToLower(*r.Pin) {
				return nil, fmt.Errorf("invalid fingerprint for %q", id)
			}
		}
		if r.MaxBytes != nil && *r.MaxBytes <= 0 {
			return nil, errors.New("expected positive maxBytes")
		}
		for _, list := range [][]string{r.Send, r.Receive} {
			seen := map[string]bool{}
			for _, kind := range list {
				switch kind {
				case "file", "image", "batch", "text", "link", "stream", "wifi":
				default:
					return nil, fmt.Errorf("unknown kind %q", kind)
				}
				if seen[kind] {
					return nil, errors.New("duplicate content kind")
				}
				seen[kind] = true
			}
		}
		for k, v := range r.Sync {
			if v != "both" || !syncName.MatchString(k) {
				return nil, errors.New("expected exact sync plan ID and both")
			}
		}
		for k, v := range r.WriteDrive {
			if k == "." || k == ".." || strings.ContainsAny(k, "*/\\") || (v != "send" && v != "receive" && v != "both") {
				return nil, errors.New("expected exact Drive name and send, receive or both")
			}
		}
		for k, v := range r.Drive {
			if v != "read" || strings.ContainsAny(k, "/\\") || k == "." || k == ".." {
				return nil, errors.New("expected a Drive root name and read permission")
			}
		}
	}
	return &Policy{cfg: c}, nil
}

// Allow implements tailshare.Config.Authorize. Drive publishing requires
// both a publication check and the ordinary Drive request check.
func (p *Policy) Allow(r tailshare.AccessRequest) bool {
	if p == nil || p.cfg.Version != 1 || r.PeerID == "" || r.Pin == "" {
		return false
	}
	dev, ok := p.cfg.Devices[r.PeerID]
	if !ok {
		return r.Kind != "sync" && r.Kind != "drive-write" && p.cfg.Default == "ask"
	}
	if dev.Pin != nil && *dev.Pin != r.Pin {
		return false
	}
	switch r.Kind {
	case "sync":
		return r.Size >= 0 && (dev.MaxBytes == nil || r.Size <= *dev.MaxBytes) && dev.Sync[r.Name] == "both"
	case "drive-write":
		if r.Size < 0 || dev.MaxBytes != nil && r.Size > *dev.MaxBytes {
			return false
		}
		mode := dev.WriteDrive[r.Name]
		return mode == "both" || r.Outgoing && mode == "send" || !r.Outgoing && mode == "receive"
	case "drive-publish":
		return r.Outgoing && (dev.Drive["*"] == "read" || dev.Drive[r.Name] == "read")
	case "drive":
		if r.Outgoing {
			return len(dev.Drive) > 0
		}
		return dev.ReadDrive
	}
	if dev.MaxBytes != nil && (r.Size < 0 || r.Size > *dev.MaxBytes) {
		return false
	}
	kinds := dev.Receive
	if r.Outgoing {
		kinds = dev.Send
	}
	for _, k := range kinds {
		if k == r.Kind {
			return true
		}
	}
	return false
}
