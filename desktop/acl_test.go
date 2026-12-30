package main

import (
	"bytes"
	"encoding/json"
	"github.com/bropines/tailshare"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestACLCLI(t *testing.T) {
	s := toolSession(t)
	allow := profileACL(s.dir)
	r := tailshare.AccessRequest{PeerID: "phone", Pin: s.pins.get("phone"), Kind: "file", Size: 5}
	if !allow(r) {
		t.Fatal("unexpected default")
	}
	path := filepath.Join(t.TempDir(), "review.json")
	data := []byte(`{"version":1,"default":"deny","devices":{"phone":{"receive":["image"]}}}`)
	write := func(p string, b []byte) {
		t.Helper()
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, data)
	var b bytes.Buffer
	cli := func(args ...string) error { b.Reset(); return aclCLI(t.Context(), s.network.api, args, &b) }
	if cli("show", "--lan=") == nil {
		t.Fatal("empty LAN selected default profile")
	}
	if err := cli("check", path); err != nil {
		t.Fatal(err)
	}
	var result struct {
		SHA string `json:"sha256"`
	}
	if err := json.Unmarshal(b.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	write(path, []byte(noACL))
	if cli("apply", "--sha256", result.SHA, path) == nil {
		t.Fatal("changed file")
	}
	write(path, data)
	if err := cli("apply", "--sha256", result.SHA, path); err != nil {
		t.Fatal(err)
	}
	if allow(r) {
		t.Fatal("file should be denied")
	}
	r.Kind = "image"
	if !allow(r) {
		t.Fatal("image should be allowed")
	}
	write(filepath.Join(s.dir, "acl.json"), []byte("{"))
	if allow(r) {
		t.Fatal("malformed rules fail open")
	}
	if err := cli("apply", "--sha256", result.SHA, path); err != nil {
		t.Fatal(err)
	}
	if err := cli("show"); err != nil || !strings.Contains(b.String(), result.SHA) {
		t.Fatal(err)
	}
}
func TestACLTool(t *testing.T) {
	s := toolSession(t)
	c := uiCommand{Accepted: true, Value: "acl-device", Options: map[string]string{"peer": "phone", "receive": "file, image", "send": "link", "folder": "Photos", "limit": "1"}, FP: s.pins.get("phone")}
	if _, err := validateTool(s, c); err != nil {
		t.Fatal(err)
	}
	if err := executeTool(t.Context(), s, c, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	allow := profileACL(s.dir)
	r := tailshare.AccessRequest{PeerID: "phone", Pin: c.FP, Kind: "file", Size: 1 << 20}
	if !allow(r) {
		t.Fatal("expected permission")
	}
	r.Size++
	if allow(r) {
		t.Fatal("size cap")
	}
	r.Kind = "drive-publish"
	r.Name = "Photos"
	r.Outgoing = true
	if !allow(r) {
		t.Fatal("drive denied")
	}
	r.Pin = strings.Repeat("b", 64)
	if allow(r) {
		t.Fatal("pin mismatch")
	}
	c.Options["receive"] = "oops"
	if executeTool(t.Context(), s, c, nil, io.Discard) == nil {
		t.Fatal("bad edit")
	}
	r.Pin = c.FP
	if !allow(r) {
		t.Fatal("bad edit changed policy")
	}
}
