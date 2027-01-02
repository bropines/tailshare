//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bropines/tailshare/ipc"
)

func waitEmbeddedSync(t *testing.T, s *instance, state string) ipc.Job {
	t.Helper()
	var status ipc.Job
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows := driveOK(t, s, `{"op":"sync_status"}`).Data.([]ipc.Job)
		if len(rows) != 1 {
			t.Fatal(rows)
		}
		status = rows[0]
		if status.State == state {
			return status
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("missing", state, status)
	return status
}

func TestEmbeddedSyncReviewHistory(t *testing.T) {
	a, b, dirs := drivePair(t, true)
	if err := os.WriteFile(filepath.Join(dirs[0], "left"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirs[1], "right"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	driveOK(t, a, `{"op":"sync_pause","id":"notes"}`)
	waitEmbeddedSync(t, a, "paused")
	driveOK(t, a, `{"op":"sync_arm","id":"notes"}`)
	round := func() {
		driveOK(t, a, `{"op":"sync_run","id":"notes"}`)
		driveApprove(t, a, "sync", true)
		driveApprove(t, b, "sync", true)
		for _, s := range []*instance{a, b} {
			if j := waitEmbeddedSync(t, s, "idle"); j.Code != "ok" {
				t.Fatal(j)
			}
		}
	}
	round()
	for _, dir := range dirs {
		for name, want := range map[string]string{"left": "first", "right": "second"} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
				t.Fatal("mismatch", dir, name, err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dirs[0], "left"), []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	round()
	list := func() []backupEntry {
		return driveOK(t, b, `{"op":"sync_backups","id":"notes"}`).Data.(map[string]any)["items"].([]backupEntry)
	}
	rows := list()
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	if b.call([]byte(`{"op":"sync_delete","id":"notes","name":"wrong"}`)).Code != "rejected" {
		t.Fatal("unauthorized deletion")
	}
	driveOK(t, b, fmt.Sprintf(`{"op":"sync_delete","id":"notes","name":%q}`, rows[0].Name))
	if len(list()) != 0 {
		t.Fatal("backup remains")
	}
	driveOK(t, b, `{"op":"sync_partials","id":"notes"}`)
	driveOK(t, b, `{"op":"sync_clear","id":"notes"}`)
}

func TestEmbeddedSyncLateHardLink(t *testing.T) {
	a, _, dirs := drivePair(t, true)
	if err := os.Link(filepath.Join(a.dir, "identity.pem"), filepath.Join(dirs[0], "external")); err != nil {
		t.Skip("no hard links")
	}
	driveOK(t, a, `{"op":"sync_run","id":"notes"}`)
	if j := waitEmbeddedSync(t, a, "review"); j.Code != "file" {
		t.Fatal(j)
	}
}

func TestEmbeddedSyncNestedProfile(t *testing.T) {
	a, _, dirs := drivePair(t, true)
	nested := filepath.Join(dirs[0], "nested")
	h, _ := fixture(t, config{Profile: nested})
	shutdown(h)
	driveOK(t, a, `{"op":"sync_run","id":"notes"}`)
	if j := waitEmbeddedSync(t, a, "review"); j.Code != "file" {
		t.Fatal(j)
	}
}
