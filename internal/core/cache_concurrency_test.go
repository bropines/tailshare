package core

import (
	"context"
	"io"
	"math/rand"
	"os"
	"testing"
	"time"
)

func waitCache(t *testing.T, ready func() bool) {
	t.Helper()
	until := time.Now().Add(4 * time.Second)
	for !ready() {
		if time.Now().After(until) {
			t.Fatal("cache operation did not start")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSmartInflightBudget(t *testing.T) {
	for _, shared := range []bool{false, true} {
		name := "reader"
		if shared {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			gate := make(chan struct{})
			defer close(gate)
			var budget *ResourceBudget
			if shared {
				budget, _ = NewResourceBudget(ResourceLimits{DriveRAMBytes: 1})
			}
			data := make([]byte, 5<<20)
			rand.New(rand.NewSource(42)).Read(data)
			r := cacheDriveBudget(t, data, gate, budget, false)
			// Even when one extent is larger than the window, one request can
			// advance. A different extent must wait before entering the network.
			cfg := CacheConfig{RAMBytes: 1}
			a := cacheReader(t, r, cfg)
			b := a
			waiting := &a.flights
			if shared {
				b = cacheReader(t, r, cfg)
				waiting = &budget.driveFlight
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			first, stop := context.WithCancel(ctx)
			defer stop()
			one, two := make(chan error, 1), make(chan error, 1)
			go func() { one <- a.WriteRange(first, io.Discard, 0, 1) }()
			waitCache(t, func() bool { return r.next.Load() == 1 })
			go func() { two <- b.WriteRange(ctx, io.Discard, r.parts[1].start, 1) }()
			waitCache(t, func() bool {
				waiting.mu.Lock()
				defer waiting.mu.Unlock()
				return waiting.changed != nil && waiting.active == 1 && waiting.used == int64(r.parts[0].size)
			})
			if r.next.Load() != 1 {
				t.Fatal("unbounded fetches")
			}
			stop()
			if err := <-one; err != context.Canceled {
				t.Fatal(err)
			}
			waitCache(t, func() bool { return r.next.Load() == 2 })
			b.Close()
			if err := <-two; err != ErrClosed {
				t.Fatal(err)
			}
			a.Close()
			if waiting.active != 0 || waiting.used != 0 {
				t.Fatal("leaked flight")
			}
		})
	}
}

func TestSmartIndependentDiskQueues(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	data := make([]byte, 5<<20)
	rand.New(rand.NewSource(42)).Read(data)
	r := cacheDrive(t, data, nil)
	cfg := CacheConfig{RAMBytes: 8 << 20, DiskBytes: 8 << 20, Dir: t.TempDir(), Prefetch: true}
	a := cacheReader(t, r, cfg)
	if err := a.WriteRange(ctx, io.Discard, 0, 1); err != nil {
		t.Fatal(err)
	}
	// Simulate stalled storage for the second extent. The first is a RAM
	// hit, and an unrelated cache root may continue to commit to disk.
	a.diskMu.Lock()
	diskDone := make(chan error, 1)
	go func() { diskDone <- a.WriteRange(ctx, io.Discard, r.parts[1].start, 1) }()
	func() {
		defer a.diskMu.Unlock()
		waitCache(t, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.active == 1 })
		done := make(chan error, 1)
		go func() { done <- a.WriteRange(ctx, io.Discard, 0, 1) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("disk blocked memory hit")
		}
		if a.Clear() != ErrBusy {
			t.Fatal("cleared active snapshot")
		}
		cfg.Dir = t.TempDir()
		b := cacheReader(t, r, cfg)
		a.pool.mu.Lock()
		defer a.pool.mu.Unlock()
		go func() { done <- b.Pin(ctx) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("unrelated directory blocked")
		}
	}()
	if err := <-diskDone; err != nil {
		t.Fatal(err)
	}
}

func TestSmartConcurrentPinQuota(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := CacheConfig{Dir: t.TempDir(), DiskBytes: 4}
	readers := []*SmartReader{
		cacheReader(t, cacheDrive(t, []byte("aaaa"), nil), cfg),
		cacheReader(t, cacheDrive(t, []byte("bbbb"), nil), cfg),
	}
	done := make(chan error, 2)
	for _, c := range readers {
		go func() { done <- c.Pin(ctx) }()
	}
	var pinned, busy int
	for range readers {
		switch err := <-done; err {
		case nil:
			pinned++
		case ErrBusy:
			busy++
		default:
			t.Fatal(err)
		}
	}
	if pinned != 1 || busy != 1 {
		t.Fatal("quota race", pinned, busy)
	}
	for _, c := range readers {
		c.Close()
	}
	ids, err := ListPinned(cfg.Dir)
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	if err = ClearDriveCache(cfg.Dir); err != nil {
		t.Fatal(err)
	}
	if items, err := os.ReadDir(cfg.Dir); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestSmartCloseWhilePinning(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	r := cacheDrive(t, []byte("data"), gate)
	cfg := CacheConfig{Dir: t.TempDir(), DiskBytes: 4}
	c := cacheReader(t, r, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Pin(ctx) }()
	waitCache(t, func() bool { return r.next.Load() == 1 })
	if err := c.Clear(); err != ErrBusy {
		t.Fatal(err)
	}
	c.Close()
	if err := <-done; err != ErrClosed {
		t.Fatal(err)
	}
	if err := ClearDriveCache(cfg.Dir); err != nil {
		t.Fatal(err)
	}
}
