package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
)

type syncRecord struct {
	Version              int
	Binding, State, Code string
	Next                 time.Time
	// Only digests are retained. The immutable map is replaced after delivery.
	Files map[string]string
}

func syncDigest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func syncOverlap(a, b string) bool {
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		root, path := pair[0], pair[1]
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" || runtime.GOOS == "ios" {
			root, path = strings.ToLower(root), strings.ToLower(path)
		}
		if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

func (s *Service) loadSync(p SyncPlan) (*syncTask, error) {
	root, err := os.Lstat(p.Directory)
	if err != nil || !root.IsDir() {
		return nil, ts.ErrFile
	}
	actual, err := filepath.EvalSymlinks(p.Directory)
	if err != nil {
		return nil, err
	}
	for _, other := range s.sync.tasks {
		if (p.TwoWay != nil || other.plan.TwoWay != nil) && (syncOverlap(actual, other.actual) || os.SameFile(root, other.root)) {
			return nil, ts.ErrProtocol
		}
	}
	for _, priv := range []string{s.cfg.OutboxDir, s.cfg.Engine.ReceiveDir, s.cfg.Engine.ReceiptDir} {
		if priv == "" {
			continue
		}
		name, err := filepath.EvalSymlinks(priv)
		if err != nil || syncOverlap(actual, name) {
			return nil, ts.ErrFile
		}
	}
	// No untrusted strings become filenames. A new approved scope may not
	// inherit events or checkpoints from the previous peer/profile.
	scopeFields := []any{ts.Fingerprint(s.cfg.Engine.Certificate), p.ID, p.Peer, p.Pin, actual, p.Exchange != nil, p.MaxBytes, p.Interval, p.Timeout}
	if p.TwoWay != nil {
		scopeFields = append(scopeFields, "two-way-v1", p.TwoWay.Delete)
	}
	scope, err := json.Marshal(scopeFields)
	if err != nil {
		return nil, err
	}
	binding := syncDigest(string(scope))
	path := filepath.Join(s.cfg.OutboxDir, "sync-"+binding+".json")
	task := &syncTask{plan: p, root: root, actual: actual, path: path}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		r := syncRecord{Version: 1, Binding: binding, State: "idle", Next: p.Start.UTC()}
		if p.Start.IsZero() && p.Interval > 0 {
			r.Next = time.Now().UTC().Add(p.Interval)
		}
		if err = writeSync(path, r); err != nil {
			return nil, err
		}
		task.record = r
		return task, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, ts.ErrFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, st) {
		f.Close()
		return nil, ts.ErrFile
	}
	data, err := io.ReadAll(io.LimitReader(f, st.Size()+1))
	f.Close()
	r := &task.record
	if err != nil || int64(len(data)) != st.Size() || json.Unmarshal(data, r) != nil || r.Version != 1 || r.Binding != binding || len(r.Files) > 4096 {
		return nil, ts.ErrFile
	}
	// Canonical encoding rejects duplicate fields and future formats.
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(data, canonical) {
		return nil, ts.ErrFile
	}
	for key, value := range r.Files {
		if !validPin(key) || !validPin(value) {
			return nil, ts.ErrFile
		}
	}
	switch r.State {
	case "idle":
	case "pending":
		if r.Next.IsZero() {
			return nil, ts.ErrFile
		}
	case "paused", "review":
		if !r.Next.IsZero() {
			return nil, ts.ErrFile
		}
	case "running":
		// A batch can have been received before our process died. Only a
		// deliberate review can schedule a potentially duplicate delivery.
		r.State, r.Next, r.Code = "review", time.Time{}, "interrupted"
		if err = writeSync(path, *r); err != nil {
			return nil, err
		}
	default:
		return nil, ts.ErrFile
	}
	return task, nil
}

func writeSync(path string, r syncRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".sync-journal-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		return d.Sync()
	}
	return nil
}

// An I/O failure quarantines only this task until the next profile open.
func (s *Service) saveSync(t *syncTask, r syncRecord) error {
	err := writeSync(t.path, r)
	if err != nil {
		r.State, r.Next, r.Code = "storage", time.Time{}, ts.ErrorCode(err)
	}
	t.record = r
	if statusErr := s.syncStatus(t); err == nil {
		return statusErr
	}
	return err
}

// Only called while holding the exclusive queue lease, before starting
// workers. These numeric names are reserved inside the private outbox.
func cleanSyncTemps(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, de := range entries {
		for _, prefix := range []string{".sync-journal-", ".sync-payload-"} {
			if suffix, ok := strings.CutPrefix(de.Name(), prefix); ok && suffix != "" && strings.Trim(suffix, "0123456789") == "" && de.Type().IsRegular() {
				if err = os.Remove(filepath.Join(dir, de.Name())); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
