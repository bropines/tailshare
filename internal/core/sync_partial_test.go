package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func syncPartialFixture(t *testing.T, quota int64) (*SyncPartials, func() (*SyncPartials, error)) {
	t.Helper()
	e, g, o, _ := driveStoreFixture(t)
	open := func() (*SyncPartials, error) {
		return NewSyncPartials(t.Context(), e, g.ResumeDir, "sync-profile.json", o.PeerID, o.Pin, quota)
	}
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, open
}

func TestSyncPartialRecovery(t *testing.T) {
	raw := bytes.Repeat([]byte{0x49}, int(chunkSize)+512)
	total := int64(len(raw))
	s, open := syncPartialFixture(t, total+1)
	name := strings.Repeat("data/", 12) + ".notes"
	load := func() *SyncPartial {
		t.Helper()
		p, err := s.Open(t.Context(), name, digest(raw), total)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := load()
	if _, err := open(); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if _, err := s.Open(t.Context(), name, digest(raw), total); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if err := s.Discard(p.Path()); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if _, err := p.Write(raw[:chunkSize+17]); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Reset(); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := s.Open(t.Context(), name, digest(raw), total); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	list, err := ListPartials(s.dir)
	if err != nil || len(list) != 1 || list[0].Done != chunkSize {
		t.Fatal(list, err)
	}
	s, err = open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p = load()
	if p.Offset != chunkSize || p.PrefixSHA != digest(raw[:chunkSize]) {
		t.Fatal(p.Offset, p.PrefixSHA)
	}
	if _, err = io.MultiWriter(p, p.Hash).Write(raw[p.Offset:]); err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(p.Hash.Sum(nil)) != digest(raw) {
		t.Fatal("prefix hash missing")
	}
	if err = p.Close(false); err != nil {
		t.Fatal(err)
	}
	if n, err := ClearPartials(s.dir); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := DiscardPartial(s.dir, pieceKey(p.Path())); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if _, err := s.Open(t.Context(), "second", digest(nil), 2); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	small, err := s.Open(t.Context(), "second", digest([]byte("x")), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = small.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err = small.Close(false); err != nil {
		t.Fatal(err)
	}
	if err = s.Discard(s.dir); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if err = s.Discard(small.Path()); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p = load()
	if p.Offset != total || p.PrefixSHA != digest(raw) {
		t.Fatal(p.Offset, p.PrefixSHA)
	}
	if err = p.Reset(); err != nil {
		t.Fatal(err)
	}
	if p.Offset != 0 || p.PrefixSHA != digest(nil) || hex.EncodeToString(p.Hash.Sum(nil)) != digest(nil) {
		t.Fatal("reset failed")
	}
	if info, err := p.File.Stat(); err != nil || info.Size() != 0 {
		t.Fatal(info, err)
	}
	if _, err = p.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(false); err != nil {
		t.Fatal(err)
	}
	if err = s.Discard(p.Path()); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(s.dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestSyncPartialIsolation(t *testing.T) {
	s, _ := syncPartialFixture(t, 32)
	key := s.filename("a/name", digest(nil), 5)
	for _, other := range []string{s.filename("b/name", digest(nil), 5), s.filename("a/name", digest([]byte("b")), 5), s.filename("a/name", digest(nil), 4)} {
		if key == other {
			t.Fatal("remote metadata collision")
		}
	}
	for _, mod := range []func(*SyncPartials){
		func(x *SyncPartials) { x.peer += "1" },
		func(x *SyncPartials) { x.pin = digest(nil) },
		func(x *SyncPartials) { x.scope += "1" },
	} {
		other := *s
		mod(&other)
		if key == other.filename("a/name", digest(nil), 5) {
			t.Fatal("cross-profile reuse")
		}
	}
	s.e.cfg.Certificate.Certificate = [][]byte{[]byte("updated")}
	if key == s.filename("a/name", digest(nil), 5) {
		t.Fatal("cross-certificate reuse")
	}
	for _, bad := range []string{"", "..", "a/../b", "name/./b", "/name", "n\\m", strings.Repeat("x/", 32) + "x", strings.Repeat("x", 240) + strings.Repeat("/"+strings.Repeat("x", 240), 4)} {
		if _, err := s.Open(t.Context(), bad, digest(nil), 5); !errors.Is(err, ErrFile) {
			t.Fatal(bad, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Open(ctx, "file", digest(nil), 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSyncPartialGuards(t *testing.T) {
	s, open := syncPartialFixture(t, 4)
	key := s.filename("x", digest(nil), 5)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, key), make([]byte, 5), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(s.dir, key), 2); err != nil {
		t.Fatal(err)
	}
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Exercise the file count limit without churning 8K inodes per iteration.
	for i := 1; i < 4094; i++ {
		s.sizes[fmt.Sprint(i)] = 0
	}
	p, err := s.Open(t.Context(), "small", digest(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Open(t.Context(), "extra", digest(nil), 1); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(s.dir, key+".map"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = open(); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
}

func TestSyncPartialPrune(t *testing.T) {
	s, open := syncPartialFixture(t, 6)
	hash := digest([]byte("abc"))
	for _, name := range []string{"old", "current"} {
		p, err := s.Open(t.Context(), name, hash, 3)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write([]byte("abc")); err != nil {
			t.Fatal(err)
		}
		if err = p.Close(false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Prune(t.Context(), nil); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	keep := []SyncKeep{{Name: "current", SHA: hash, Size: 3}}
	if err = s.Prune(t.Context(), []SyncKeep{{Name: "..", SHA: hash, Size: 3}}); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = s.Prune(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	blocked := filepath.Join(s.dir, s.filename("old", hash, 3))
	writing.Store(blocked, true)
	err = s.Prune(t.Context(), keep)
	writing.Delete(blocked)
	if !errors.Is(err, ErrBusy) || s.left != 0 {
		t.Fatal(err, s.left)
	}
	if err = s.Prune(t.Context(), keep); err != nil || s.left != 3 || s.Bytes() != 3 {
		t.Fatal(err, s.left)
	}
	if _, err = os.Stat(blocked); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	p, err := s.Open(t.Context(), "current", hash, 3)
	if err != nil || p.Offset != 3 {
		t.Fatal(err, p)
	}
	if err = p.Close(false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Open(t.Context(), "new", hash, 3); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Prune(t.Context(), nil); err != nil || s.left != 6 || s.Bytes() != 0 {
		t.Fatal(err, s.left)
	}
	if entries, err := os.ReadDir(s.dir); err != nil || len(entries) > 0 {
		t.Fatal(entries, err)
	}
}
