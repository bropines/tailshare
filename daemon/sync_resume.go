package daemon

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/internal/core"
)

// ListSyncPartials returns local hints. Only an authenticated retry can
// verify that the stored bytes still match the approved source.
func (s *Service) ListSyncPartials(id string) ([]ts.Partial, error) {
	var entries []ts.Partial
	err := s.idleSyncDir(id, ".partials", func(t *syncTask, dir string) error {
		var err error
		entries, err = ts.ListPartials(dir)
		return err
	})
	return entries, err
}

// ClearSyncPartials removes only this plan's retained payloads. A trusted
// local host may erase these even after disabling Resume or revoking a pin.
func (s *Service) ClearSyncPartials(id string) (int64, error) {
	var n int64
	err := s.idleSyncDir(id, ".partials", func(t *syncTask, dir string) error {
		store, err := core.NewSyncPartials(s.ctx, s.engine, dir, filepath.Base(t.path), t.plan.Peer, t.plan.Pin, 1<<40)
		if err != nil {
			return err
		}
		defer store.Close()
		before := store.Bytes()
		err = store.Prune(s.ctx, nil)
		n = before - store.Bytes()
		return err
	})
	return n, err
}

func (s *Service) idleSyncDir(id, suffix string, fn func(*syncTask, string) error) error {
	if !s.beginWork() {
		return ts.ErrClosed
	}
	defer s.endWork()
	s.sync.mu.Lock()
	defer s.sync.mu.Unlock()
	for _, t := range s.sync.tasks {
		if t.plan.ID != id || t.plan.TwoWay == nil {
			continue
		}
		if s.sync.active == t || t.stop != nil {
			return ts.ErrBusy
		}
		dir := t.path + suffix
		if err := checkSyncPrivateRoot(dir); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return fn(t, dir)
	}
	return ts.ErrRejected
}

func checkSyncPrivateRoot(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return ts.ErrFile
	}
	return nil
}

func (x treeSession) partialStore() (*core.SyncPartials, error) {
	if err := x.treeAllowed(x.ctx, x.t); err != nil {
		return nil, err
	}
	dir := x.t.path + ".partials"
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := checkSyncPrivateRoot(dir); err != nil {
		return nil, err
	}
	p := x.t.plan
	return core.NewSyncPartials(x.ctx, x.engine, dir, filepath.Base(x.t.path), p.Peer, p.Pin, p.MaxBytes)
}

// The receiver requests a prefix only after both approvals. Hash it during
// the existing snapshot pass, then use the same hash state for the suffix.
type syncPrefix struct {
	offset int64
	sum    [32]byte
	h      hash.Hash
}

func (p *syncPrefix) read(r io.Reader, size int64) error {
	if err := binary.Read(r, binary.BigEndian, &p.offset); err != nil {
		return err
	}
	if p.offset < 0 || p.offset > size || p.offset != size && p.offset%(4<<20) != 0 {
		return ts.ErrProtocol
	}
	_, err := io.ReadFull(r, p.sum[:])
	return err
}

// Keep an independent digest for the wire pass. The original hash continues
// through the snapshot suffix so the entire source is verified before sending.
// SHA-256 cloning can be unavailable with some FIPS implementations.
func (p *syncPrefix) keep(h hash.Hash) bool {
	if cloner, ok := h.(hash.Cloner); ok && bytes.Equal(h.Sum(nil), p.sum[:]) {
		if saved, err := cloner.Clone(); err == nil {
			p.h = saved
			return true
		}
	}
	p.offset = 0
	return false
}

func (x treeSession) receivePartial(parts *core.SyncPartials, b treeBlob, buf []byte) (string, error) {
	p, err := parts.Open(x.ctx, b.path, b.file.SHA, b.file.Bytes)
	if err != nil {
		return "", err
	}
	defer p.Close(false)
	digest, err := hex.DecodeString(p.PrefixSHA)
	if err != nil || len(digest) != 32 {
		return "", ts.ErrFile
	}
	if err = x.syncFileAllowed(x.ctx, x.t, b.path, b.file.Bytes, false); err != nil {
		return "", err
	}
	if _, err = x.c.Write(append(binary.BigEndian.AppendUint64(nil, uint64(p.Offset)), digest...)); err != nil {
		return "", err
	}
	var offset int64
	if err = binary.Read(x.c, binary.BigEndian, &offset); err != nil {
		return "", err
	}
	if offset != 0 && offset != p.Offset {
		return "", ts.ErrProtocol
	}
	if err = x.syncFileAllowed(x.ctx, x.t, b.path, b.file.Bytes, false); err != nil {
		return "", err
	}
	if offset != p.Offset {
		if err = p.Reset(); err != nil {
			return "", err
		}
	}
	if err = x.copyBlob(x.c, p, b, false, buf, offset, p.Hash); err != nil {
		return "", err
	}
	if err = p.Close(false); err != nil {
		return "", err
	}
	return p.Path(), nil
}
