package daemon

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
)

const maxHistoryEntries = 16384

// SyncBackup identifies a local immutable backup. PathSHA256 hashes the
// slash-separated relative path. The content digest is taken from the name,
// not recomputed by ListSyncBackups. Verify it before restoring a backup.
type SyncBackup struct {
	Binding, PathSHA256, SHA256 string
	Bytes                       int64
	Modified                    time.Time
}

// ListSyncBackups lists a single idle plan's history, oldest first.
// Only a trusted local host can manage backups. No peer or IPC access.
func (s *Service) ListSyncBackups(id string) ([]SyncBackup, error) {
	var list []SyncBackup
	err := s.idleSyncDir(id, ".versions", func(t *syncTask, dir string) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		d, err := root.Open(".")
		if err != nil {
			return err
		}
		defer d.Close()
		entries, err := d.ReadDir(maxHistoryEntries + 2)
		if err != nil && !errors.Is(err, io.EOF) || len(entries) > maxHistoryEntries+1 {
			return ts.ErrFile
		}
		for _, entry := range entries {
			name := entry.Name()
			st, err := root.Lstat(name)
			if err != nil || !st.Mode().IsRegular() {
				return ts.ErrFile
			}
			if strings.HasPrefix(name, ".pending-") {
				continue
			}
			key, ok := strings.CutSuffix(name, ".bak")
			path, sha, _ := strings.Cut(key, "-")
			if !ok || !validPin(path) || !validPin(sha) || len(list) >= maxHistoryEntries {
				return ts.ErrFile
			}
			list = append(list, SyncBackup{filepath.Base(t.path), path, sha, st.Size(), st.ModTime().UTC()})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(list, func(a, b SyncBackup) int { return a.Modified.Compare(b.Modified) })
	return list, nil
}

// DeleteSyncBackup permanently removes exactly one listed version after
// host approval. A changed or missing entry must be reviewed again.
func (s *Service) DeleteSyncBackup(id string, b SyncBackup) error {
	if !validPin(b.PathSHA256) || !validPin(b.SHA256) {
		return ts.ErrFile
	}
	removed := false
	err := s.idleSyncDir(id, ".versions", func(t *syncTask, dir string) error {
		if b.Binding != filepath.Base(t.path) {
			return ts.ErrRejected
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		name := b.PathSHA256 + "-" + b.SHA256 + ".bak"
		st, err := root.Lstat(name)
		if err != nil || !st.Mode().IsRegular() || st.Size() != b.Bytes || !st.ModTime().Equal(b.Modified) {
			return ts.ErrFile
		}
		if err := root.Remove(name); err != nil {
			return err
		}
		removed = true
		return syncTreeDir(root, ".")
	})
	if err == nil && !removed {
		return ts.ErrFile
	}
	return err
}
