package core

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// A link that serves one 4 MiB block every 40 ms has constant aggregate
// throughput. Alternating completions on two independent controllers used
// to let each grow to 32 by stealing the other one's share.
func TestSharedPathModel(t *testing.T) {
	for _, tc := range []struct {
		name        string
		jobs        int
		independent bool
		peak        int
	}{
		{"single", 1, false, 8}, {"two", 2, false, 8}, {"scalable", 2, true, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var windows streamWindows
			var flows []*streamFlow
			for range tc.jobs {
				f := windows.join("peer", 32, []entry{{Total: 1 << 30}})
				flows = append(flows, f)
				defer f.leave()
			}
			w := flows[0].w
			peak := w.lanes
			for i := range tc.jobs * 256 {
				f := flows[i%tc.jobs]
				if f.w != w {
					t.Fatal("split controller")
				}
				epoch, wait := f.reserve()
				if wait != nil {
					t.Fatal("unexpected wait")
				}
				n := w.lanes
				if tc.independent {
					n = 1
				}
				lanes := f.complete(epoch, chunkSize, blockTiming{exchange: time.Duration(n) * 40 * time.Millisecond}, true)
				peak = max(peak, lanes)
			}
			if peak != tc.peak {
				t.Fatalf("peak %d, want %d", peak, tc.peak)
			}
		})
	}
}

func TestWindowProbeFillsBeforeMeasuring(t *testing.T) {
	var windows streamWindows
	f := windows.join("peer", 32, []entry{{Total: 1 << 30}})
	defer f.leave()
	// First four samples at eight lanes still resemble the old four-lane
	// window. A steady eight-lane window gives no speedup.
	for i := range 24 {
		epoch, _ := f.reserve()
		delay := 160 * time.Millisecond
		if i >= 12 {
			delay = 320 * time.Millisecond
		}
		lanes := f.complete(epoch, chunkSize, blockTiming{exchange: delay}, true)
		if lanes > 8 {
			t.Fatal("accepted a transient gain")
		}
	}
	if f.w.lanes != 4 {
		t.Fatalf("no rollback: %d", f.w.lanes)
	}
}

func TestWindowWaiterCancellation(t *testing.T) {
	var windows streamWindows
	list := []entry{{Total: chunkSize}}
	a := windows.join("a", 1, list)
	b := windows.join("a", 1, list)
	c := windows.join("a", 1, list)
	epoch, _ := a.reserve()
	_, one := b.reserve()
	_, two := c.reserve()
	if one == nil || two == nil {
		t.Fatal("did not share limit")
	}
	a.complete(epoch, chunkSize, blockTiming{}, false)
	select {
	case <-one:
	default:
		t.Fatal("first waiter not notified")
	}
	select {
	case <-two:
		t.Fatal("skipped FIFO head")
	default:
	}
	b.leave()
	select {
	case <-two:
	default:
		t.Fatal("cancelled waiter lost permit")
	}
	epoch, wait := c.reserve()
	if wait != nil {
		t.Fatal("third waiter still blocked")
	}
	c.complete(epoch, chunkSize, blockTiming{}, false)
	c.leave()
	a.leave()
	if len(windows.peers) != 0 {
		t.Fatal("leaked window")
	}
}

func TestWindowFailureAndIsolation(t *testing.T) {
	var windows streamWindows
	list := []entry{{Total: chunkSize}}
	a := windows.join("a", 32, list)
	b := windows.join("a", 32, list)
	other := windows.join("b", 32, list)
	tiny := windows.join("a", 32, []entry{{Total: smallFile}})
	defer a.leave()
	defer b.leave()
	defer other.leave()
	defer tiny.leave()
	a.failure(0)
	b.failure(0)
	if a.w.lanes != 2 || b.w.lanes != 2 || other.w.lanes != 4 || tiny.w.lanes != 4 {
		t.Fatal("failure leaked across peers or cut twice")
	}
}

// Hold an entire four-block initial window in Dial. The second SendFile
// must wait despite 28 free engine slots, then complete before the first
// transfer once a single block is released.
func TestConcurrentBulkShareWindow(t *testing.T) {
	t.Run("overlap", func(t *testing.T) { checkBulkWindow(t, false) })
	t.Run("cancel waiting job", func(t *testing.T) { checkBulkWindow(t, true) })
}
func checkBulkWindow(t *testing.T, cancelWaiting bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var calls atomic.Int32
	started := make(chan struct{}, 4)
	permit := make(chan struct{})
	a, b := pairConfigured(t, 0, -1, [2]int{32, 32}, func(i int, c *Config) {
		if i != 0 {
			return
		}
		dial := c.Dial
		c.Dial = func(ctx context.Context, id string) (net.Conn, error) {
			if ctx.Value(tagKey{}) == "first" {
				if n := calls.Add(1); n >= 2 && n <= 5 {
					started <- struct{}{}
					select {
					case <-permit:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			}
			return dial(ctx, id)
		}
	})
	send := func(ctx context.Context, name string, size int64) <-chan error {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- a.SendFile(WithTag(ctx, name), "peer", path, name, "") }()
		if err := b.Accept(b.next(t, "offer").ID); err != nil {
			t.Fatal(err)
		}
		return done
	}
	first := send(ctx, "first", 4*chunkSize)
	for range 4 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	secondCtx, stop := context.WithCancel(ctx)
	defer stop()
	second := send(secondCtx, "second", smallFile+1)
	for {
		a.windows.mu.Lock()
		w := a.windows.peers["peer"]
		queued := w != nil && w.active == 4 && w.waiting.Len() == 1
		a.windows.mu.Unlock()
		if queued {
			break
		}
		select {
		case err := <-second:
			t.Fatal("second transfer bypassed window", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
			runtime.Gosched()
		}
	}
	wait := func(done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if cancelWaiting {
		stop()
		select {
		case err := <-second:
			if err != context.Canceled {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	} else {
		select {
		case permit <- struct{}{}:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		wait(second)
	}
	close(permit)
	wait(first)
	a.uploads.assertEmpty(t)
	a.windows.mu.Lock()
	defer a.windows.mu.Unlock()
	if len(a.windows.peers) != 0 {
		t.Fatal("window not released")
	}
}
