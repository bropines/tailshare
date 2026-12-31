package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func driveStoreFixture(t *testing.T) (*Engine, *writeGrant, DriveWriteOffer, string) {
	t.Helper()
	ctx := t.Context()
	e := &Engine{ctx: ctx}
	o := DriveWriteOffer{PeerID: "peer", Pin: digest([]byte("peer key")), Share: "Docs", Name: "sub/notes", Size: chunkSize + 17}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	g := &writeGrant{DriveWriteGrant: DriveWriteGrant{PeerID: o.PeerID, Pin: o.Pin, Share: o.Share, Dir: t.TempDir(), ResumeDir: dir, Quota: 2 * o.Size}, ctx: ctx, resumeInfo: info}
	return e, g, o, digest([]byte("version"))
}

func TestDriveResumeStoreRecovery(t *testing.T) {
	e, g, o, v := driveStoreFixture(t)
	ctx := t.Context()
	src := bytes.Repeat([]byte{0xAB}, int(o.Size))
	p, err := e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if p.Offset != 0 || p.PrefixSHA != digest(nil) {
		t.Fatal(p.Offset, p.PrefixSHA)
	}
	if n, err := p.Write(src[:chunkSize+11]); err != nil || int64(n) != chunkSize+11 {
		t.Fatal(n, err)
	}
	if n, err := p.Write(src); n != 0 || !errors.Is(err, ErrFile) {
		t.Fatal("overflow", n, err)
	}
	// Simulate process death after a complete block but midway through
	// the next one. Close only the OS handle without normal cleanup.
	if err := p.File.Close(); err != nil {
		t.Fatal(err)
	}
	p.release()
	if err := os.WriteFile(p.path+".map.tmp", []byte("torn journal"), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := ListPartials(g.ResumeDir)
	if err != nil || len(list) != 1 || list[0].Done != chunkSize || list[0].Name != "notes" {
		t.Fatal(list, err)
	}
	e = &Engine{ctx: ctx}
	p, err = e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if p.Offset != chunkSize || p.PrefixSHA != digest(src[:chunkSize]) {
		t.Fatal(p.Offset, p.PrefixSHA)
	}
	if _, err := p.Write(src[chunkSize:]); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(false); err != nil {
		t.Fatal(err)
	}
	p, err = e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if p.Offset != o.Size || p.PrefixSHA != digest(src) {
		t.Fatal("tail lost", p.Offset, p.PrefixSHA)
	}
	raw, err := io.ReadAll(io.NewSectionReader(p.File, 0, o.Size+1))
	if err != nil || !bytes.Equal(raw, src) {
		t.Fatal(len(raw), err)
	}
	if err = p.Close(true); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(g.ResumeDir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestDriveResumeStoreQuotaAndDiscard(t *testing.T) {
	e, g, o, v := driveStoreFixture(t)
	ctx := t.Context()
	p, err := e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Write(make([]byte, chunkSize)); err != nil {
		t.Fatal(err)
	}
	if n, err := ClearPartials(g.ResumeDir); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := DiscardPartial(g.ResumeDir, p.pieces.Key); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if err := e.discardDriveResume(ctx, g, o, v); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	other := digest([]byte("second"))
	if _, err := e.openDriveResume(ctx, g, o, other); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if err := p.Close(false); err != nil {
		t.Fatal(err)
	}
	g.Quota = o.Size + chunkSize - 1
	if _, err := e.openDriveResume(ctx, g, o, other); !errors.Is(err, ErrFile) {
		t.Fatal("quota", err)
	}
	g.Quota++
	p, err = e.openDriveResume(ctx, g, o, other)
	if err != nil {
		t.Fatal(err)
	}
	if p.Offset != 0 {
		t.Fatal("cross-version reuse", p.Offset)
	}
	if err = p.Close(false); err != nil {
		t.Fatal(err)
	}
	if err := e.discardDriveResume(ctx, g, o, other); err != nil {
		t.Fatal(err)
	}
	if entries, err := ListPartials(g.ResumeDir); err != nil || len(entries) != 1 || entries[0].Done != chunkSize {
		t.Fatal(entries, err)
	}
	if err := e.discardDriveResume(ctx, g, o, v); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(g.ResumeDir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestDriveResumeStoreIdentity(t *testing.T) {
	e, g, o, v := driveStoreFixture(t)
	want := e.driveResumePath(g, o, v)
	for i, mutate := range []func(*writeGrant, *DriveWriteOffer){
		func(g *writeGrant, o *DriveWriteOffer) { g.Dir += "2" },
		func(g *writeGrant, o *DriveWriteOffer) { o.PeerID += "2" },
		func(g *writeGrant, o *DriveWriteOffer) { o.Pin = digest(nil) },
		func(g *writeGrant, o *DriveWriteOffer) { o.Share += "2" },
		func(g *writeGrant, o *DriveWriteOffer) { o.Name = "other/notes" },
		func(g *writeGrant, o *DriveWriteOffer) { o.Previous = digest(nil) },
		func(g *writeGrant, o *DriveWriteOffer) { o.Size++ },
	} {
		copyG, copyO := *g, o
		mutate(&copyG, &copyO)
		if e.driveResumePath(&copyG, copyO, v) == want {
			t.Fatal("unchanged key", i)
		}
	}
	e.cfg.Certificate.Certificate = [][]byte{[]byte("new identity")}
	if e.driveResumePath(g, o, v) == want {
		t.Fatal("cross-identity reuse")
	}
}

func TestDriveResumeStoreRecoveryGuards(t *testing.T) {
	e, g, o, v := driveStoreFixture(t)
	ctx := t.Context()
	p, err := e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Write(make([]byte, o.Size)); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(false); err != nil {
		t.Fatal(err)
	}
	if err = os.Truncate(p.path, chunkSize+3); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("modified"), 0); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if p.Offset != chunkSize || p.PrefixSHA == digest(make([]byte, chunkSize)) {
		t.Fatal("trusted stale prefix", p.Offset, p.PrefixSHA)
	}
	if err = p.Close(false); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p.path+".map", []byte("torn"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err = e.openDriveResume(ctx, g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	if p.Offset != 0 {
		t.Fatal("trusted corrupt map")
	}
	if err = p.Close(true); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = e.openDriveResume(cancelled, g, o, v); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = os.Mkdir(p.path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = e.openDriveResume(ctx, g, o, v); !errors.Is(err, ErrFile) {
		t.Fatal("directory", err)
	}
	if err = e.discardDriveResume(ctx, g, o, v); !errors.Is(err, ErrFile) {
		t.Fatal("discard directory", err)
	}
	if err := os.Remove(p.path); err != nil {
		t.Fatal(err)
	}
	g.resumeInfo, err = os.Stat(g.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.openDriveResume(ctx, g, o, v); !errors.Is(err, ErrFile) {
		t.Fatal("changed root", err)
	}
}

func TestDriveResumeStoreRejectLink(t *testing.T) {
	e, g, o, v := driveStoreFixture(t)
	path := e.driveResumePath(g, o, v)
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(outside, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skip(err)
	}
	if _, err := e.openDriveResume(t.Context(), g, o, v); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if err := e.discardDriveResume(t.Context(), g, o, v); !errors.Is(err, ErrFile) {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(outside); err != nil || string(raw) != "untouched" {
		t.Fatal(err)
	}
}

func TestDriveResumeFailedMapCommit(t *testing.T) {
	e, g, o, v := driveStoreFixture(t)
	p, err := e.openDriveResume(t.Context(), g, o, v)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(false)
	if err := os.Mkdir(p.path+".map.tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write(make([]byte, chunkSize)); err == nil {
		t.Fatal("expected journal error")
	}
	if p.pieces.Done != 0 || p.pieces.has(0) {
		t.Fatalf("uncommitted checkpoint: %+v", p.pieces)
	}
}
