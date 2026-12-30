package core

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testProfile(t *testing.T, e *Engine, root, name string, limit int64) *CacheProfile {
	t.Helper()
	p, err := e.OpenCacheProfile(root, name, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func TestCacheProfileQuota(t *testing.T) {
	ctx := t.Context()
	payload := bytes.Repeat([]byte{7}, 65536)
	r := cacheDrive(t, payload, nil)
	root := casStaging(t)
	cfg := CacheConfig{RAMBytes: 1 << 20, DiskBytes: 1 << 20}
	p := testProfile(t, r.e, root, "home", 2<<20)
	if _, err := r.e.OpenCacheProfile(root, "home", 2<<20); err != ErrBusy {
		t.Fatal(err)
	}
	c, err := p.SmartReader(ctx, r, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.PinNamed(ctx, "data.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.OpenCAS(ctx, "peer", 1<<20+1); err != ErrBusy {
		t.Fatal(err)
	}
	s, err := p.OpenCAS(ctx, "peer", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.Prime(ctx, driveFixture(t, payload))
	if err != nil || id != r.id {
		t.Fatal(id, err)
	}
	if _, err = p.OpenCAS(ctx, "peer", 1<<20); err != ErrBusy {
		t.Fatal(err)
	}
	u, err := p.Usage(ctx)
	if err != nil || u.Active != 2 || u.Pins != 1 || u.CASBytes != s.Stats().Bytes || u.SnapshotBytes != r.total || u.Committed != 2<<20 || u.Limit != 2<<20 {
		t.Fatal(u, err)
	}
	if p.SetLimit(ctx, 1<<20) != ErrBusy || p.Clear(ctx) != ErrBusy || p.Close() != ErrBusy {
		t.Fatal("active leases ignored")
	}
	c.Close()
	// Idle pins must survive a failed all-or-nothing busy check.
	if p.ClearPeer(ctx, "peer") != ErrBusy {
		t.Fatal("active CAS ignored")
	}
	rows, err := p.PinnedEntries(ctx, "peer")
	if err != nil || len(rows) != 1 || rows[0].Name != "data.bin" {
		t.Fatal(rows, err)
	}
	if s.Close() != nil || p.Close() != nil {
		t.Fatal("close")
	}
	if _, err = p.Usage(ctx); err != ErrClosed {
		t.Fatal(err)
	}
	p = testProfile(t, r.e, root, "home", 1)
	u, err = p.Usage(ctx)
	used := r.total + s.Stats().Bytes
	if err != nil || u.Committed != used || u.Active != 0 || u.Pins != 1 {
		t.Fatal(u, err)
	}
	if _, err = p.OpenPinned(ctx, "peer", id, cfg); err != ErrBusy {
		t.Fatal(err)
	}
	if p.SetLimit(ctx, used-1) != ErrBusy || p.SetLimit(ctx, 2<<20) != nil {
		t.Fatal("resize")
	}
	other := testProfile(t, r.e, root, "work", 2<<20)
	if _, err = other.OpenPinned(ctx, "peer", id, cfg); err == nil {
		t.Fatal("pin leaked")
	}
	otherCAS, err := other.OpenCAS(ctx, "peer", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if otherCAS.Stats().Blocks != 0 {
		t.Fatal("CAS leaked")
	}
	otherCAS.Close()
	if err = other.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if err = p.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if u, err = p.Usage(ctx); err != nil || u.Committed != 0 || u.Pins != 0 {
		t.Fatal(u, err)
	}
}

func TestCacheProfileRevocation(t *testing.T) {
	ctx := t.Context()
	payload := []byte("profile-private")
	r := cacheDrive(t, payload, nil)
	var pin atomic.Value
	pin.Store(r.e.cfg.Pin("peer"))
	r.e.cfg.Pin = func(string) string { return pin.Load().(string) }
	var denied atomic.Bool
	r.e.cfg.Authorize = func(a AccessRequest) bool { return !denied.Load() }
	p := testProfile(t, r.e, casStaging(t), "test", 3<<20)
	cfg := CacheConfig{RAMBytes: 1 << 20, DiskBytes: 1 << 20}
	c, err := p.SmartReader(ctx, r, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	c.Close()
	s, err := p.OpenCAS(ctx, "peer", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Prime(ctx, driveFixture(t, payload)); err != nil {
		t.Fatal(err)
	}
	// Offline reads and failed authorization must never trigger the network.
	var attempts atomic.Int64
	rawDial := r.e.cfg.Dial
	r.e.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) { attempts.Add(1); return rawDial(ctx, id) }
	offline, err := p.OpenPinned(ctx, "peer", r.id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer offline.Close()
	if err = offline.WriteRange(ctx, io.Discard, 0, r.Size()); err != nil {
		t.Fatal(err)
	}
	denied.Store(true)
	if rows, err := p.PinnedEntries(ctx, "peer"); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, err = offline.ReadAtContext(ctx, make([]byte, 1), 0); err != ErrRejected {
		t.Fatal(err)
	}
	if _, err = s.Export(ctx, r.id, casStaging(t)); err != ErrRejected {
		t.Fatal(err)
	}
	denied.Store(false)
	if err = offline.WriteRange(ctx, io.Discard, 0, r.Size()); err != nil {
		t.Fatal(err)
	}
	pin.Store(digest([]byte("next-key")))
	if _, err = offline.ReadAtContext(ctx, make([]byte, 1), 0); err != ErrRejected {
		t.Fatal(err)
	}
	if _, err = s.Export(ctx, r.id, casStaging(t)); err != ErrUntrusted {
		t.Fatal(err)
	}
	if _, err = p.OpenPinned(ctx, "peer", r.id, cfg); err == nil {
		t.Fatal("previous key data visible")
	}
	other, err := p.OpenCAS(ctx, "peer", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = other.Prime(ctx, driveFixture(t, payload)); err != nil {
		t.Fatal(err)
	}
	if err = p.PurgeRevoked(ctx, "peer"); err != ErrBusy {
		t.Fatal("active stale readers", err)
	}
	offline.Close()
	s.Close()
	if err = p.PurgeRevoked(ctx, "peer"); err != nil {
		t.Fatal(err)
	}
	u, err := p.Usage(ctx)
	if err != nil || u.CASBytes != other.Stats().Bytes || u.Pins != 0 || u.SnapshotBytes != 0 || u.Active != 1 || attempts.Load() != 0 {
		t.Fatal(u, err, attempts.Load())
	}
	other.Close()
	pin.Store("")
	if err = p.PurgeRevoked(ctx, "peer"); err != nil {
		t.Fatal(err)
	}
	if u, err = p.Usage(ctx); err != nil || u.Committed != 0 {
		t.Fatal(u, err)
	}
}

func TestCacheProfileActiveRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	gate := make(chan struct{})
	r := cacheDrive(t, []byte("data"), gate)
	p := testProfile(t, r.e, casStaging(t), "profile", 1<<20)
	c, err := p.SmartReader(ctx, r, CacheConfig{DiskBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	result := make(chan error, 1)
	go func() { result <- c.WriteRange(ctx, io.Discard, 0, r.total) }()
	waitCache(t, func() bool { return r.next.Load() > 0 })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			if err := p.Clear(ctx); err != ErrBusy {
				t.Error(err)
			}
			if u, err := p.Usage(ctx); err != nil || u.Active < 1 {
				t.Error(u, err)
			}
			if _, err := p.SmartReader(ctx, r, CacheConfig{DiskBytes: 1 << 20}); err != ErrBusy {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(gate)
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err = p.Clear(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCacheProfileBoundary(t *testing.T) {
	ctx := t.Context()
	r := cacheDrive(t, []byte("data"), nil)
	root := casStaging(t)
	p := testProfile(t, r.e, root, "test/../profile", 1<<20)
	if _, err := p.SmartReader(ctx, r, CacheConfig{DiskBytes: 1, Dir: root}); err != ErrFile {
		t.Fatal(err)
	}
	if _, err := r.e.OpenCacheProfile(root, "", 1); err != ErrFile {
		t.Fatal(err)
	}
	if _, err := r.e.OpenCacheProfile(root, "user", 0); err != ErrFile {
		t.Fatal(err)
	}
	if _, err := r.e.OpenCacheProfile("relative", "user", 42); err != ErrFile {
		t.Fatal(err)
	}
	if err := p.ClearPeer(ctx, ""); err != ErrFile {
		t.Fatal(err)
	}
	if err := p.PurgeRevoked(ctx, ""); err != ErrFile {
		t.Fatal(err)
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.OpenCAS(c, "peer", 1<<20); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := p.Usage(c); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := r.e.OpenCacheProfile(root, "test/../profile", 1); err != ErrBusy {
		t.Fatal(err)
	}
	s, err := p.OpenCAS(ctx, "peer", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	unknown := filepath.Join(s.dir, "foreign")
	if err := os.WriteFile(unknown, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Clear(ctx); err == nil {
		t.Fatal("removed unrelated file")
	}
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		outside := casStaging(t)
		src := filepath.Join(outside, "secret")
		if err := os.WriteFile(src, []byte("safe"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(src, filepath.Join(s.dir, strings.Repeat("a", 64)+".blk")); err != nil {
			t.Fatal(err)
		}
		if err := p.Clear(ctx); err == nil {
			t.Fatal("managed symlink accepted")
		}
		if data, err := os.ReadFile(src); err != nil || string(data) != "safe" {
			t.Fatal(err)
		}
	}
}

func TestCacheProfileOfflineMiss(t *testing.T) {
	ctx := t.Context()
	r := cacheDrive(t, []byte("offline"), nil)
	p := testProfile(t, r.e, casStaging(t), "test", 1<<20)
	cfg := CacheConfig{DiskBytes: 1 << 20}
	c, err := p.SmartReader(ctx, r, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	c.Close()
	var attempts atomic.Int64
	r.e.cfg.Dial = func(context.Context, string) (net.Conn, error) { attempts.Add(1); return nil, net.ErrClosed }
	offline, err := p.OpenPinned(ctx, "peer", r.id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer offline.Close()
	if err = os.Remove(filepath.Join(offline.dir, keyOf(r.parts[0]).name())); err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if err = offline.WriteRange(ctx, &dst, 0, r.total); err != ErrFile || dst.Len() != 0 || attempts.Load() != 0 {
		t.Fatal(err, dst.Len(), attempts.Load())
	}
}
