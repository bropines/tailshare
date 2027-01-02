// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func drivePair(t *testing.T, plans bool) (*instance, *instance, [2]string) {
	t.Helper()
	var configs [2]config
	var dirs [2]string
	for i := range 2 {
		dirs[i] = filepath.Join(t.TempDir(), "notes")
		if err := os.Mkdir(dirs[i], 0700); err != nil {
			t.Fatal(err)
		}
		cfg := config{Profile: filepath.Join(t.TempDir(), "profile"), Drive: &driveConfig{RAM: 1 << 20, Disk: 8 << 20, CAS: 4 << 20}}
		cfg.ACL = `{"version":1,"default":"deny","devices":{"other":{"drive":{"notes":"read"},"readDrive":true,"writeDrive":{"Docs":"both"},"sync":{"notes":"both"},"send":["file","batch"],"receive":["file","batch"]}}}`
		if plans {
			cfg.Drive.Plans = []syncConfig{{ID: "notes", Peer: "other", Path: dirs[i], MaxBytes: 1 << 20, TwoWay: true, Resume: true, Timeout: 15}}
		}
		configs[i] = cfg
	}
	h, bootstrap := fixture(t, config{Profile: configs[0].Profile})
	if shutdown(h) != ok {
		t.Fatal("bootstrap")
	}
	configs[1].Listen = "127.0.0.1:0"
	configs[1].Peers = []peer{{ID: "other", Pin: bootstrap.pin, Address: "127.0.0.1:0"}}
	_, b := fixture(t, configs[1])
	configs[0].Peers = []peer{{ID: "other", Pin: b.pin, Address: b.address}}
	_, a := fixture(t, configs[0])
	return a, b, dirs
}

func driveOK(t *testing.T, s *instance, req string) result {
	t.Helper()
	r := s.call([]byte(req))
	if r.Code != "ok" {
		t.Fatalf("request %s: %v", req, r)
	}
	return r
}

func driveApprove(t *testing.T, s *instance, kind string, accept bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p := s.call([]byte(`{"op":"drive_prompt"}`))
		if p.Code == "offer" {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if p.Code != "ok" || p.ID == "" || p.Data.(map[string]any)["kind"] != kind {
			t.Fatal(p)
		}
		if s.call([]byte(`{"op":"drive_decide","id":"not-current","allow":true}`)).Code == "ok" {
			t.Fatal("stale prompt")
		}
		request := fmt.Sprintf(`{"op":"drive_decide","id":%q,"allow":%v}`, p.ID, accept)
		driveOK(t, s, request)
		if s.call([]byte(request)).Code == "ok" {
			t.Fatal("double approval")
		}
		return
	}
	t.Fatal("missing prompt", kind)
}

func TestEmbeddedDriveCatalogReadPin(t *testing.T) {
	a, b, dirs := drivePair(t, false)
	path := filepath.Join(dirs[1], "hello")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	driveOK(t, b, fmt.Sprintf(`{"op":"drive_publish","peer":"other","path":%q,"ttl_seconds":60,"times":true}`, dirs[1]))
	catalog := driveOK(t, a, `{"op":"drive_catalog","peer":"other"}`)
	rows := catalog.Data.(map[string]any)["items"].([]ts.TimedDriveEntry)
	if len(rows) != 2 || rows[1].Name != "notes/hello" || rows[1].ModifiedMS == nil {
		t.Fatal(rows)
	}
	id := rows[1].ID
	req := func(op string) string { return fmt.Sprintf(`{"op":%q,"peer":"other","id":%q}`, op, id) }
	driveOK(t, a, `{"op":"drive_set_limit","quota":16777216}`)
	repaired := driveOK(t, a, fmt.Sprintf(`{"op":"drive_repair","peer":"other","id":%q,"path":%q}`, id, path))
	if repaired.Data.(map[string]any)["reused"].(int64) != 5 {
		t.Fatal(repaired)
	}
	f := driveOK(t, a, req("drive_fetch"))
	if buf, err := os.ReadFile(f.Data.(map[string]any)["path"].(string)); err != nil || string(buf) != "hello" {
		t.Fatal("fetch", err)
	}
	read := func(offline bool) {
		r := driveOK(t, a, fmt.Sprintf(`{"op":"drive_read","peer":"other","id":%q,"offset":1,"length":4,"offline":%v}`, id, offline))
		if string(r.Data.(map[string]any)["bytes"].([]byte)) != "ello" {
			t.Fatal(r)
		}
	}
	read(false)
	driveOK(t, a, req("drive_pin"))
	driveOK(t, b, `{"op":"drive_stop"}`)
	read(true)
	usage := driveOK(t, a, `{"op":"drive_usage"}`).Data.(ts.CacheUsage)
	if usage.Pins != 1 || usage.Active != 0 {
		t.Fatal(usage)
	}
	driveOK(t, a, `{"op":"drive_clear","peer":"other"}`)
	if a.call([]byte(fmt.Sprintf(`{"op":"drive_read","peer":"other","id":%q,"length":1,"offline":true}`, id))).Code == "ok" {
		t.Fatal("cleared pin read")
	}
}

func TestEmbeddedDriveWriteApproval(t *testing.T) {
	a, b, dirs := drivePair(t, false)
	path := filepath.Join(dirs[0], "hello")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if b.call([]byte(fmt.Sprintf(`{"op":"drive_grant","peer":"other","share":"Denied","path":%q,"quota":1048576,"ttl_seconds":60}`, dirs[1]))).Code != "rejected" {
		t.Fatal("ACL bypass")
	}
	driveOK(t, b, fmt.Sprintf(`{"op":"drive_grant","peer":"other","share":"Docs","path":%q,"quota":1048576,"ttl_seconds":60,"resume":true}`, dirs[1]))
	write := func(accept bool) result {
		req := fmt.Sprintf(`{"op":"drive_write","peer":"other","share":"Docs","name":"hello","path":%q,"resume":true}`, path)
		done := make(chan result, 1)
		go func() { done <- a.call([]byte(req)) }()
		driveApprove(t, b, "write", accept)
		select {
		case r := <-done:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("write timeout")
			return result{}
		}
	}
	dst := filepath.Join(dirs[1], "hello")
	if r := write(false); r.Code != "rejected" {
		t.Fatal(r)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("denied write")
	}
	if r := write(true); r.Code != "ok" {
		t.Fatal(r)
	}
	if buf, err := os.ReadFile(dst); err != nil || string(buf) != "hello" {
		t.Fatal("missing write", err)
	}
	driveOK(t, b, `{"op":"drive_revoke"}`)
}

func TestEmbeddedDriveSecurity(t *testing.T) {
	c := config{Profile: filepath.Join(t.TempDir(), "p"), Drive: &driveConfig{}, ACL: `{"version":1,"default":"ask","devices":{}}`}
	if h, code := open(encode(t, c)); code == ok {
		shutdown(h)
		t.Fatal("default ask allowed")
	}
	a, b, dirs := drivePair(t, false)
	for _, path := range []string{b.dir, filepath.Dir(b.dir), filepath.Join(b.dir, "inbox"), "relative"} {
		if b.call([]byte(fmt.Sprintf(`{"op":"drive_publish","peer":"other","path":%q,"ttl_seconds":60}`, path))).Code == "ok" {
			t.Fatal("published", path)
		}
	}
	if err := os.Link(filepath.Join(b.dir, "identity.pem"), filepath.Join(dirs[1], "secret")); err != nil {
		t.Skip("hard link unavailable")
	}
	if b.call([]byte(fmt.Sprintf(`{"op":"drive_publish","peer":"other","path":%q,"ttl_seconds":60}`, dirs[1]))).Code == "ok" {
		t.Fatal("published key")
	}
	if a.call([]byte(`{"op":"drive_read","peer":"other","id":"u","length":524289}`)).Code != "invalid" {
		t.Fatal("unbounded read")
	}
}

func TestEmbeddedReviewPagination(t *testing.T) {
	_, s := fixture(t, config{Profile: filepath.Join(t.TempDir(), "p"), Drive: &driveConfig{}, ACL: `{"version":1,"default":"deny","devices":{}}`})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- s.askDrive(ctx, "sync", strings.Repeat("x", promptPage+32)) }()
	var r result
	for r.ID == "" && ctx.Err() == nil {
		r = s.call([]byte(`{"op":"drive_prompt"}`))
		time.Sleep(time.Millisecond)
	}
	if r.ID == "" {
		t.Fatal("no review")
	}
	if b, _ := json.Marshal(r); len(b) >= replyCapacity {
		t.Fatal("oversized response")
	}
	accept := fmt.Sprintf(`{"op":"drive_decide","id":%q,"allow":true}`, r.ID)
	if s.call([]byte(accept)).Code == "ok" {
		t.Fatal("truncated review accepted")
	}
	driveOK(t, s, fmt.Sprintf(`{"op":"drive_prompt","id":%q,"offset":%d}`, r.ID, promptPage))
	driveOK(t, s, accept)
	if !<-done {
		t.Fatal("acceptance lost")
	}
}
