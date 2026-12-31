//go:build windows || linux || darwin || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ts "github.com/bropines/tailshare"
)

func treeFixture(t *testing.T) (*Service, *syncTask) {
	t.Helper()
	f := syncFixture(t)
	f.cfg.Engine.Authorize = func(ts.AccessRequest) bool { return true }
	s := f.service(t)
	return s, s.sync.tasks[0]
}

func treeEntry(data string) syncFile { return syncFile{syncDigest(data), int64(len(data))} }
func treePut(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func treeCheck(t *testing.T, path, data string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != data {
		t.Fatalf("expected %q found %q (%v)", data, got, err)
	}
}

func TestSyncTreeApply(t *testing.T) {
	s, task := treeFixture(t)
	dir := task.plan.Directory
	treePut(t, dir, "folder/update", "old")
	deleted := treePut(t, dir, "removed", "delete")
	treePut(t, dir, "same", "unchanged")
	old, err := s.scanTree(t.Context(), task)
	if err != nil || len(old) != 3 {
		t.Fatal(old, err)
	}
	data := treeEntry("new")
	next := syncTree{"folder/update": data, "same": old["same"], "folder/update.conflict": old["folder/update"], "duplicate/also": data}
	blob := treePut(t, t.TempDir(), "incoming", "new")
	if err = s.applyTree(t.Context(), task, old, next, map[string]string{data.SHA: blob}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(deleted); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	got, err := s.scanTree(t.Context(), task)
	if err != nil || !maps.Equal(got, next) {
		t.Fatal(got, err)
	}
	treePut(t, dir, "folder/update.conflict", "edit")
	treePut(t, dir, "duplicate/also", "edit")
	treeCheck(t, filepath.Join(dir, "folder", "update"), "new")
	treeCheck(t, blob, "new")
	treeCheck(t, filepath.Join(task.path+".versions", backupName("folder/update", old["folder/update"])), "old")
	treeCheck(t, filepath.Join(task.path+".versions", backupName("removed", old["removed"])), "delete")
}

func TestSyncTreeReject(t *testing.T) {
	for _, reason := range []string{"policy", "revoked", "cancel", "edited", "mark", "mark-corrupt", "changed-stage", "quota", "symlink", "backup-quota", "backup-link", "bad-blob", "missing-blob", "new-parent"} {
		t.Run(reason, func(t *testing.T) {
			s, task := treeFixture(t)
			path := treePut(t, task.plan.Directory, "first", "old")
			old, err := s.scanTree(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := "old"
			data := treeEntry("new")
			next := syncTree{"first": data, "second": data}
			blob := treePut(t, t.TempDir(), "incoming", "new")
			switch reason {
			case "policy":
				s.cfg.Engine.Authorize = func(r ts.AccessRequest) bool { return r.Outgoing }
			case "revoked":
				deny := false
				s.cfg.Sync.Allow = func(context.Context, SyncPlan) bool { return !deny }
				s.cfg.Engine.MarkFile = func(string) error { deny = true; return nil }
			case "cancel":
				cancel()
			case "edited":
				want = "edit"
				treePut(t, task.plan.Directory, "first", want)
			case "mark":
				s.cfg.Engine.MarkFile = func(string) error { return ts.ErrRejected }
			case "mark-corrupt":
				s.cfg.Engine.MarkFile = func(p string) error { return os.WriteFile(p, []byte("bad"), 0600) }
			case "changed-stage":
				var first string
				s.cfg.Engine.MarkFile = func(p string) error {
					if first == "" {
						first = p
						return nil
					}
					return os.WriteFile(first, []byte("wrong"), 0600)
				}
			case "quota":
				task.plan.MaxBytes = 5
			case "backup-quota":
				task.plan.MaxBytes = 6
				treePut(t, task.path+".versions", "old-version", "1234")
			case "symlink":
				if err := os.Symlink(t.TempDir(), filepath.Join(task.plan.Directory, "link")); err != nil {
					t.Skip(err)
				}
			case "backup-link":
				if err := os.Symlink(t.TempDir(), task.path+".versions"); err != nil {
					t.Skip(err)
				}
			case "bad-blob":
				treePut(t, filepath.Dir(blob), "incoming", "bad")
			case "missing-blob":
				blob = ""
			case "new-parent":
				if err := os.Mkdir(filepath.Join(task.plan.Directory, "second"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.applyTree(ctx, task, old, next, map[string]string{data.SHA: blob}); err == nil {
				t.Fatal("unexpected success")
			}
			treeCheck(t, path, want)
			entries, err := os.ReadDir(task.plan.Directory)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".ts-sync-") {
					t.Fatal("stage leaked")
				}
			}
		})
	}
}

func TestSyncTreePaths(t *testing.T) {
	f := treeEntry("abcd")
	for _, name := range []string{"", "..", ".", "file/../evil", "a/COM3.txt", "/absolute", "a\\b", "a//b", "a:stream", "a\n", ".ts-write-123", "t/.TS-SYNC-123", strings.Repeat("a/", 32) + "b", strings.Repeat("x", 241)} {
		if (syncTree{name: f}).validate() == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	for _, tree := range []syncTree{nil, {"a": f, "a/x": f}, {"A/x": f, "a/y": f}, {"x": {SHA: "abc"}}, {"x": {SHA: f.SHA, Bytes: -1}}, {"x": f, "b": {SHA: f.SHA, Bytes: 2}}} {
		if tree.validate() == nil {
			t.Fatal("invalid tree accepted", tree)
		}
	}
	s, task := treeFixture(t)
	treePut(t, task.plan.Directory, "dir/.ts-sync-orphan", "secret")
	if _, err := s.scanTree(t.Context(), task); err == nil {
		t.Fatal("orphan should force review")
	}
}

func TestSyncTreeBackupReused(t *testing.T) {
	s, task := treeFixture(t)
	task.plan.MaxBytes = 3
	version := treeEntry("one")
	old := syncTree{"name": version}
	root := task.plan.Directory
	history := filepath.Join(task.path+".versions", backupName("name", version))
	for i := range 3 {
		live := treePut(t, root, "name", "one")
		if i == 2 {
			if err := os.WriteFile(history, []byte("bad"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		err := s.applyTree(t.Context(), task, old, syncTree{}, nil)
		if i == 2 {
			if err == nil {
				t.Fatal("corrupt backup accepted")
			}
			treeCheck(t, live, "one")
			continue
		}
		if err != nil {
			t.Fatal(i, err)
		}
		treeCheck(t, history, "one")
		if _, err = os.Stat(live); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestSyncTreePrivateStages(t *testing.T) {
	for _, suffix := range []string{".part", ".part.writing", ".pieces", ".pieces.map", ".pieces.map.tmp"} {
		name := "." + strings.Repeat("a", 64) + suffix
		if !reservedSyncName(name) || validTreePart(name) {
			t.Fatal(name)
		}
	}
	if reservedSyncName("report.part") || reservedSyncName(".user.pieces") {
		t.Fatal("unrelated names blocked")
	}
}

func TestSyncTreeBackupPendingLink(t *testing.T) {
	s, task := treeFixture(t)
	task.plan.MaxBytes = 3
	old := syncTree{"name": treeEntry("old")}
	treePut(t, task.plan.Directory, "name", "old")
	versions := task.path + ".versions"
	archive := treePut(t, versions, backupName("name", old["name"]), "old")
	stage := filepath.Join(versions, ".pending-linked")
	if err := os.Link(archive, stage); err != nil {
		t.Fatal(err)
	}
	if err := s.applyTree(t.Context(), task, old, syncTree{}, nil); err != nil {
		t.Fatal(err)
	}
	treeCheck(t, archive, "old")
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
