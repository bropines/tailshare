package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func cacheDrive(t *testing.T, b []byte, gate <-chan struct{}) *RemoteDrive {
	t.Helper()
	ctx := context.Background()
	var d *Drive
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 0 {
			dial := c.Dial
			var count atomic.Int32
			c.Dial = func(ctx context.Context, p string) (net.Conn, error) {
				if gate != nil && count.Add(1) > 1 {
					select {
					case <-gate:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return dial(ctx, p)
			}
			return
		}
		var err error
		d, err = NewDrive(ctx, driveFixture(t, b), map[string]string{"peer": c.Pin("peer")})
		if err != nil {
			t.Fatal(err)
		}
		c.Drive = d
	})
	r, err := a.OpenDrive(ctx, d.ID(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func cacheReader(t *testing.T, r *RemoteDrive, cfg CacheConfig) *SmartReader {
	t.Helper()
	c, err := r.SmartReader(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestSmartPin(t *testing.T) {
	ctx := context.Background()
	b := make([]byte, 6<<20)
	rand.New(rand.NewSource(42)).Read(b)
	r := cacheDrive(t, b, nil)
	cfg := CacheConfig{Dir: t.TempDir(), DiskBytes: r.Size(), RAMBytes: 1 << 20}
	c := cacheReader(t, r, cfg)
	if err := c.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ClearDriveCache(cfg.Dir); err != ErrBusy {
		t.Fatal(err)
	}
	if _, err := OpenPinnedDrive(ctx, r.id, cfg); err != ErrBusy {
		t.Fatal(err)
	}
	if ids, err := ListPinned(cfg.Dir); err != nil || len(ids) != 1 || ids[0] != r.id {
		t.Fatal(ids, err)
	}
	if c.ram.used > cfg.RAMBytes || c.disk.used > cfg.DiskBytes {
		t.Fatal("budget")
	}
	c.Close()
	if _, err := c.ReadAtContext(ctx, b[:1], 0); err != ErrClosed {
		t.Fatal(err)
	}
	r.e.Close()
	offline, err := OpenPinnedDrive(ctx, r.id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer offline.Close()
	var dst bytes.Buffer
	if err := offline.WriteRange(ctx, &dst, 19, r.Size()-19); err != nil || !bytes.Equal(dst.Bytes(), b[19:]) {
		t.Fatal(err)
	}
	if n, err := offline.ReadAtContext(ctx, b[:2], r.Size()-1); n != 1 || err != io.EOF {
		t.Fatal(n, err)
	}
	offline.Close()
	p := r.parts[0]
	if err := os.WriteFile(filepath.Join(c.dir, keyOf(p).name()), make([]byte, p.size), 0600); err != nil {
		t.Fatal(err)
	}
	offline, err = OpenPinnedDrive(ctx, r.id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer offline.Close()
	if n, err := offline.ReadAtContext(ctx, b[:1], 0); n != 0 || err != ErrFile {
		t.Fatal(n, err)
	}
	if err := offline.Clear(); err != nil {
		t.Fatal(err)
	}
	offline.Close()
	if _, err := OpenPinnedDrive(ctx, r.id, cfg); err == nil {
		t.Fatal("pin retained")
	}
}

func TestSmartQuota(t *testing.T) {
	ctx := context.Background()
	cfg := CacheConfig{DiskBytes: 4, Dir: t.TempDir()}
	a := cacheReader(t, cacheDrive(t, []byte("aaaa"), nil), cfg)
	if err := a.WriteRange(ctx, io.Discard, 0, 4); err != nil {
		t.Fatal(err)
	}
	b := cacheReader(t, cacheDrive(t, []byte("bbbb"), nil), cfg)
	if err := b.Pin(ctx); err != ErrBusy {
		t.Fatal(err)
	}
	a.Close()
	if err := b.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	b.Close()
	a = cacheReader(t, a.drive, cfg)
	if err := a.Pin(ctx); err != ErrBusy {
		t.Fatal(err)
	}
	if err := a.WriteRange(ctx, io.Discard, 0, 4); err != nil || a.disk.used != 0 {
		t.Fatal(err)
	}
	a.Close()
	if err := ClearDriveCache(cfg.Dir); err != nil {
		t.Fatal(err)
	}
	if ids, err := ListPinned(cfg.Dir); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
}

func TestSmartCoalesce(t *testing.T) {
	gate := make(chan struct{})
	r := cacheDrive(t, []byte("sample"), gate)
	c := cacheReader(t, r, CacheConfig{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 2)
	for _, req := range []context.Context{first, ctx} {
		go func() { done <- c.WriteRange(req, io.Discard, 0, 6) }()
	}
	for {
		c.mu.Lock()
		f := c.pending[keyOf(r.parts[0])]
		waiting := f != nil && f.waiters == 2
		c.mu.Unlock()
		if waiting {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
	close(gate)
	if err := <-done; err != nil || r.next.Load() != 1 {
		t.Fatal(err, r.next.Load())
	}
}

func TestSmartPrefetch(t *testing.T) {
	b := make([]byte, 10<<20)
	rand.New(rand.NewSource(42)).Read(b)
	r := cacheDrive(t, b, nil)
	c := cacheReader(t, r, CacheConfig{RAMBytes: 2 * maxExtent, Prefetch: true})
	ctx := context.Background()
	for _, i := range []int{2, 0} {
		if err := c.WriteRange(ctx, io.Discard, r.parts[i].start, 1); err != nil {
			t.Fatal(err)
		}
	}
	c.wg.Wait()
	if r.next.Load() != 2 {
		t.Fatal("random prefetch")
	}
	if err := c.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteRange(ctx, io.Discard, 0, r.parts[1].start+1); err != nil {
		t.Fatal(err)
	}
	c.wg.Wait()
	if r.next.Load() != 5 {
		t.Fatal("sequential prefetch", r.next.Load())
	}
}

func TestSmartRepairAndIndex(t *testing.T) {
	ctx := context.Background()
	cfg := CacheConfig{Dir: t.TempDir(), DiskBytes: 64}
	r := cacheDrive(t, []byte("original"), nil)
	c := cacheReader(t, r, cfg)
	if err := c.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.dir, keyOf(r.parts[0]).name())
	if err := os.WriteFile(path, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if err := c.WriteRange(ctx, &dst, 0, 8); err != nil || dst.String() != "original" || r.next.Load() != 2 {
		t.Fatal(err)
	}
	c.Close()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "original" {
		t.Fatal(err)
	}
	index := r.encode()
	index[0] ^= 1
	if err := os.WriteFile(filepath.Join(c.dir, "index"), index, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPinnedDrive(ctx, r.id, cfg); err != ErrFile {
		t.Fatal(err)
	}
	if ids, err := ListPinned(cfg.Dir); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
}

func TestSmartEvict(t *testing.T) {
	b := make([]byte, 8<<20)
	rand.New(rand.NewSource(42)).Read(b)
	r := cacheDrive(t, b, nil)
	limit := int64(0)
	for _, p := range r.parts {
		limit = max(limit, int64(p.size))
	}
	c := cacheReader(t, r, CacheConfig{RAMBytes: limit, DiskBytes: limit, Dir: t.TempDir()})
	if err := c.Pin(context.Background()); err != ErrFile {
		t.Fatal(err)
	}
	for _, p := range r.parts {
		if err := c.WriteRange(context.Background(), io.Discard, p.start, 1); err != nil {
			t.Fatal(err)
		}
		if c.ram.used > limit || c.disk.used > limit {
			t.Fatal("exceeded limit")
		}
	}
	if c.ram.touch(keyOf(r.parts[0])) != nil || c.disk.touch(keyOf(r.parts[0])) != nil {
		t.Fatal("retained oldest")
	}
}

func TestNamedPin(t *testing.T) {
	ctx := context.Background()
	cfg := CacheConfig{Dir: t.TempDir(), DiskBytes: 1 << 20}
	r, err := cacheDrive(t, []byte("named"), nil).SmartReader(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.PinNamed(ctx, "../unsafe"); err != ErrFile {
		t.Fatal(err)
	}
	if err = r.PinNamed(ctx, "фото.png"); err != nil {
		t.Fatal(err)
	}
	rows, err := PinnedEntries(ctx, cfg.Dir)
	if err != nil || len(rows) != 1 || rows[0].Name != "фото.png" || rows[0].Size != 5 {
		t.Fatal(rows, err)
	}
	if err = r.Clear(); err != nil {
		t.Fatal(err)
	}
	if rows, err = PinnedEntries(ctx, cfg.Dir); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}
