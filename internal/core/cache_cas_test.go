package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func casOpen(t *testing.T, e *Engine, dir, profile, peer string, limit int64) *ContentStore {
	t.Helper()
	s, err := e.OpenCAS(dir, profile, peer, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
func casReader(t *testing.T, r *RemoteDrive, s *ContentStore) *SmartReader {
	t.Helper()
	c, err := r.SmartReaderWithCAS(context.Background(), CacheConfig{}, s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func casStaging(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
func casExport(t *testing.T, s *ContentStore, id string, want []byte) *os.File {
	t.Helper()
	f, err := s.Export(context.Background(), id, casStaging(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close(); os.Remove(f.Name()) })
	b, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(b, want) {
		t.Fatal("export mismatch", err)
	}
	return f
}
func TestCASShiftedRevisions(t *testing.T) {
	ctx := context.Background()
	base := make([]byte, 12<<20)
	rand.New(rand.NewSource(47)).Read(base)
	data := append(bytes.Repeat([]byte{27}, 4391), base...)
	r := cacheDrive(t, data, nil)
	root := t.TempDir()
	s := casOpen(t, r.e, root, "home", "peer", 32<<20)
	f := driveFixture(t, base)
	if _, err := f.Seek(11, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	id, err := s.Prime(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if offset, _ := f.Seek(0, io.SeekCurrent); offset != 11 {
		t.Fatal("changed input position", offset)
	}
	snap, err := scanSnapshot(ctx, f)
	if err != nil || id != digest(snap.encode()) {
		t.Fatal("nonportable index", err)
	}
	before := s.Stats()
	if _, err := s.Prime(ctx, f); err != nil || s.Stats().Bytes != before.Bytes {
		t.Fatal("duplicate charged", err)
	}
	c := casReader(t, r, s)
	var dst bytes.Buffer
	n, err := c.Fetch(ctx, &dst, nil)
	if err != nil || !bytes.Equal(dst.Bytes(), data) || n < 6<<20 || n >= int64(len(data)) {
		t.Fatal("shifted revision", n, err, s.Stats())
	}
	t.Logf("reused %d of %d from previous revision", n, len(data))
	if s.Stats().HitBytes != n || s.Stats().WriteErrors != 0 {
		t.Fatal(s.Stats())
	}
	if s.Close() != ErrBusy || s.Clear() != ErrBusy {
		t.Fatal("released active store")
	}
	c.Close()
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = casOpen(t, r.e, root, "home", "peer", 32<<20)
	casExport(t, s, id, base)
	casExport(t, s, r.id, data)
	c = casReader(t, r, s)
	if n, err = c.Fetch(ctx, io.Discard, nil); err != nil || n != int64(len(data)) {
		t.Fatal(n, err)
	}
	c.Close()
	if err = s.Clear(); err != nil || s.Stats().Bytes != 0 {
		t.Fatal(err, s.Stats())
	}
	if _, err = s.Export(ctx, id, casStaging(t)); err == nil {
		t.Fatal("cleared export")
	}
}

func TestCASScopeAndRevoke(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	b := []byte("profile-private")
	r := cacheDrive(t, b, nil)
	pin := r.e.cfg.Pin("peer")
	r.e.cfg.Pin = func(string) string { return pin }
	s := casOpen(t, r.e, root, "home", "peer", 1<<20)
	if _, err := r.e.OpenCAS(root, "home", "peer", 1<<20); err != ErrBusy {
		t.Fatal(err)
	}
	if _, err := s.Prime(ctx, driveFixture(t, b)); err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][2]string{{"work", "peer"}, {"home", "other"}} {
		other := casOpen(t, r.e, root, scope[0], scope[1], 1<<20)
		if _, err := other.Export(ctx, r.id, casStaging(t)); err == nil || other.Stats().Blocks != 0 {
			t.Fatal("cross scope data", err)
		}
		if scope[1] == "other" {
			if _, err := r.SmartReaderWithCAS(ctx, CacheConfig{}, other); err != ErrUntrusted {
				t.Fatal(err)
			}
		}
	}
	c := casReader(t, r, s)
	r.e.cfg.Pin = func(string) string { return digest([]byte("changed")) }
	if _, err := c.ReadAtContext(ctx, b, 0); err != ErrRejected {
		t.Fatal(err)
	}
	if _, err := s.Export(ctx, r.id, casStaging(t)); err != ErrUntrusted {
		t.Fatal(err)
	}
	c.Close()
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
}
func TestCASRepairAndBound(t *testing.T) {
	ctx := context.Background()
	data := []byte("correct data")
	r := cacheDrive(t, data, nil)
	root := t.TempDir()
	s := casOpen(t, r.e, root, "p", "peer", 1<<20)
	if id, err := s.Prime(ctx, driveFixture(t, data)); err != nil || id != r.id {
		t.Fatal(err, id)
	}
	path := filepath.Join(s.dir, keyOf(r.parts[0]).name())
	corrupt := func(b []byte) {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	corrupt(bytes.Repeat([]byte{0}, len(data)))
	tmp := casStaging(t)
	if _, err := s.Export(ctx, r.id, tmp); err == nil {
		t.Fatal("published corrupt export")
	}
	files, err := os.ReadDir(tmp)
	if err != nil || len(files) != 0 {
		t.Fatal("leaked temp", err)
	}
	c := casReader(t, r, s)
	if n, err := c.Fetch(ctx, io.Discard, nil); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	c.Close()
	casExport(t, s, r.id, data)
	corrupt([]byte("truncated"))
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = casOpen(t, r.e, root, "p", "peer", 1<<20)
	if _, err = s.Prime(ctx, driveFixture(t, data)); err != nil || s.Stats().Blocks != 2 {
		t.Fatal(err, s.Stats())
	}
	corrupt([]byte("altered"))
	if n, err := s.Verify(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if s.Stats().Corrupt != 2 {
		t.Fatal(s.Stats())
	}
	s.Close()
	s = casOpen(t, r.e, root, "p", "peer", int64(len(data)))
	c = casReader(t, r, s)
	if _, err := c.Fetch(ctx, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.Bytes > st.Limit || st.WriteErrors != 1 {
		t.Fatal(st)
	}
}

func TestCASConcurrentReaders(t *testing.T) {
	ctx := context.Background()
	data := bytes.Repeat([]byte("repeat"), 1<<17)
	r := cacheDrive(t, data, nil)
	s := casOpen(t, r.e, t.TempDir(), "p", "peer", 4<<20)
	c := casReader(t, r, s)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Prime(cancelled, driveFixture(t, data)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.Export(cancelled, r.id, casStaging(t)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			b := make([]byte, len(data))
			if _, err := c.ReadAtContext(ctx, b, 0); err != nil || !bytes.Equal(b, data) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	c.Close()
	if st := s.Stats(); st.Bytes != int64(len(data)) {
		t.Fatal(st)
	}
}

func TestCASOutboxDelivery(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := casOpen(t, a.Engine, t.TempDir(), "main", "peer", 4<<20)
	data := []byte("export as a stable queue source")
	id, err := s.Prime(ctx, driveFixture(t, data))
	if err != nil {
		t.Fatal(err)
	}
	f := casExport(t, s, id, data)
	q := openTestQueue(t, a)
	j, err := q.Enqueue(ctx, "peer", f, "cas.txt", time.Time{}, 1)
	if err != nil || j.SHA256 != digest(data) {
		t.Fatal(err, j)
	}
	f.Close()
	if err = os.Remove(f.Name()); err != nil {
		t.Fatal(err)
	}
	if err = s.Clear(); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := q.RunJob(ctx, j.ID); result <- err }()
	if err = b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(fileResult(t, b).Path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal(err)
	}
}

func TestCASBasisAndWrongDigest(t *testing.T) {
	data := bytes.Repeat([]byte("basis"), 1<<15)
	r := cacheDrive(t, data, nil)
	s := casOpen(t, r.e, t.TempDir(), "main", "peer", 4<<20)
	c := casReader(t, r, s)
	ctx := context.Background()
	if n, err := c.Fetch(ctx, io.Discard, driveFixture(t, data)); err != nil || n != int64(len(data)) {
		t.Fatal(n, err)
	}
	c.Close()
	casExport(t, s, r.id, data)
	snap := r.snapshot
	snap.sum[0] ^= 1
	if err := s.putManifest(ctx, snap); err != nil {
		t.Fatal(err)
	}
	stage := casStaging(t)
	if _, err := s.Export(ctx, digest(snap.encode()), stage); err != ErrFile {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(stage); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestCASNoSymlink(t *testing.T) {
	r := cacheDrive(t, []byte("basis"), nil)
	root := t.TempDir()
	s := casOpen(t, r.e, root, "main", "peer", 4<<20)
	s.Close()
	path := filepath.Join(s.dir, keyOf(r.parts[0]).name())
	if err := os.Symlink(driveFixture(t, []byte("basis")).Name(), path); err != nil {
		t.Skip(err)
	}
	if _, err := r.e.OpenCAS(root, "main", "peer", 4<<20); err != ErrFile {
		t.Fatal(err)
	}
}
