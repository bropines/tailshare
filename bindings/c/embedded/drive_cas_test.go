// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ts "github.com/bropines/tailshare"
)

func TestEmbeddedDriveCASIsolation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "basis")
	if err := os.WriteFile(path, []byte("top secret"), 0600); err != nil {
		t.Fatal(err)
	}
	c := config{
		Profile: filepath.Join(t.TempDir(), "profile"),
		Drive:   &driveConfig{Disk: 2 << 20, CAS: 1 << 20},
		ACL:     `{"version":1,"default":"deny","devices":{"bob":{"readDrive":true},"joe":{"readDrive":true}}}`,
		Peers:   []peer{{ID: "bob", Pin: strings.Repeat("a", 64), Address: "127.0.0.1:0"}, {ID: "joe", Pin: strings.Repeat("b", 64), Address: "127.0.0.2:0"}, {ID: "no", Pin: strings.Repeat("c", 64), Address: "127.0.0.3:0"}},
	}
	h, s := fixture(t, c)
	prime := fmt.Sprintf(`{"op":"drive_cas_prime","peer":"bob","path":%q}`, path)
	id := driveOK(t, s, prime).Data.(map[string]any)["id"].(string)
	root := filepath.Join(t.TempDir(), "exports")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	export := fmt.Sprintf(`{"op":"drive_cas_export","id":%q,"peer":"bob","path":%q}`, id, root)
	if r := s.call([]byte(strings.Replace(export, "bob", "joe", 1))); r.Code == "ok" {
		t.Fatal("cross-peer export")
	}
	for _, req := range []string{prime, export, `{"op":"drive_cas_stats","peer":"bob"}`} {
		if r := s.call([]byte(strings.Replace(req, `"bob"`, `"no"`, 1))); r.Code != "rejected" {
			t.Fatal("ACL bypass", r)
		}
	}
	if r := s.call([]byte(fmt.Sprintf(`{"op":"drive_cas_export","id":%q,"peer":"bob","path":%q}`, id, s.dir))); r.Code == "ok" {
		t.Fatal("export into profile")
	}
	if r := s.call([]byte(fmt.Sprintf(`{"op":"drive_cas_prime","peer":"bob","path":%q}`, filepath.Join(s.dir, "identity.pem")))); r.Code == "ok" {
		t.Fatal("cached identity")
	}
	out := driveOK(t, s, export).Data.(map[string]any)["path"].(string)
	if buf, err := os.ReadFile(out); err != nil || string(buf) != "top secret" {
		t.Fatal("wrong export", err)
	}
	if shutdown(h) != ok {
		t.Fatal("shutdown")
	}
	saved := c.Peers
	c.Peers = c.Peers[1:]
	h, s = fixture(t, c)
	driveOK(t, s, `{"op":"drive_purge_revoked","peer":"bob"}`)
	if u := driveOK(t, s, `{"op":"drive_usage"}`).Data.(ts.CacheUsage); u.CASBytes != 0 {
		t.Fatal(u)
	}
	shutdown(h)
	c.Peers = saved
	h, s = fixture(t, c)
	driveOK(t, s, prime)
	shutdown(h)
	c.Peers[0].Pin = strings.Repeat("d", 64)
	_, s = fixture(t, c)
	if r := s.call([]byte(export)); r.Code == "ok" {
		t.Fatal("old pin exported")
	}
	if r := driveOK(t, s, `{"op":"drive_cas_stats","peer":"bob"}`).Data.(ts.CASStats); r.Bytes != 0 {
		t.Fatal("old scope visible")
	}
}

func TestEmbeddedDriveCASFetch(t *testing.T) {
	a, b, dirs := drivePair(t, false)
	body := strings.Repeat("loopback", 10000)
	path := filepath.Join(dirs[1], "hello")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	driveOK(t, b, fmt.Sprintf(`{"op":"drive_publish","peer":"other","path":%q,"ttl_seconds":60}`, dirs[1]))
	id := driveOK(t, a, `{"op":"drive_catalog","peer":"other"}`).Data.(map[string]any)["items"].([]ts.TimedDriveEntry)[1].ID
	get := fmt.Sprintf(`{"op":"drive_cas_fetch","peer":"other","id":%q}`, id)
	driveOK(t, a, get)
	hit := driveOK(t, a, get).Data.(map[string]any)
	if hit["reused"].(int64) != int64(len(body)) {
		t.Fatal(hit)
	}
	r := driveOK(t, a, fmt.Sprintf(`{"op":"drive_cas_read","peer":"other","id":%q,"offset":2,"length":4}`, id))
	if string(r.Data.(map[string]any)["bytes"].([]byte)) != body[2:6] {
		t.Fatal("range mismatch")
	}
	driveOK(t, a, fmt.Sprintf(`{"op":"drive_pin","peer":"other","id":%q}`, id))
	usage := driveOK(t, a, `{"op":"drive_usage"}`).Data.(ts.CacheUsage)
	if usage.CASBytes == 0 || usage.Pins != 1 || usage.Committed > usage.Limit || usage.Active != 0 {
		t.Fatal(usage)
	}
	driveOK(t, a, `{"op":"drive_cas_verify","peer":"other"}`)
	driveOK(t, a, `{"op":"drive_cas_clear","peer":"other"}`)
	usage = driveOK(t, a, `{"op":"drive_usage"}`).Data.(ts.CacheUsage)
	if usage.CASBytes != 0 || usage.Pins != 1 {
		t.Fatal(usage)
	}
}

func TestEmbeddedDriveCASBadLimit(t *testing.T) {
	for _, limit := range []int64{-1, 1025} {
		c := config{Profile: filepath.Join(t.TempDir(), "profile"), Drive: &driveConfig{Disk: 1024, CAS: limit}, ACL: `{"version":1,"default":"deny","devices":{}}`}
		if h, code := open(encode(t, c)); code == ok {
			shutdown(h)
			t.Fatal("invalid CAS limit", limit)
		}
	}
}
