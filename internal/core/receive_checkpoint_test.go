package core

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// No timing assumptions about disk speed. Stall the checkpoint operation
// while more out-of-order workers finish and verify lock ownership directly.
func TestCheckpointCoalescesVerifiedPrefixes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const base int64 = 37
	const total = base + 47*chunkSize + 1
	e := new(Engine)
	s := &reception{ctx: ctx, base: base, part: filepath.Join(t.TempDir(), "file.part"), last: time.Now(), targets: []target{{total: total}}, signal: make(chan struct{}, 1)}
	writes := make(chan int64, 4)
	resume := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.waitForChunks(s, func(path string, n int64) error {
			writes <- n
			if n == base+16*chunkSize {
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
			return checkpoint(path, n)
		})
	}()
	advance := func(prefix int64) {
		e.mu.Lock()
		s.prefix = prefix
		s.wake()
		e.mu.Unlock()
	}
	advance(16)
	select {
	case n := <-writes:
		if n != base+16*chunkSize {
			t.Fatal(n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no checkpoint")
	}
	if !e.mu.TryLock() {
		t.Fatal("checkpoint blocked engine")
	}
	e.mu.Unlock()
	advance(32)
	advance(48)
	close(resume)
	select {
	case n := <-writes:
		if n != total {
			t.Fatal("expected latest complete boundary", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lost prefix")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("session hung")
	}
	b, err := os.ReadFile(s.part + ".writing")
	if err != nil || len(b) != 8 || binary.BigEndian.Uint64(b) != uint64(total) || len(writes) != 0 {
		t.Fatal("stale checkpoint", err)
	}
}

// Exercise the real .part owner and its write reservation. Both a cancellation
// (truncate) and a failed commit (remove) must wait for the journal writer.
func TestCheckpointBeforePartCleanup(t *testing.T) {
	for _, commit := range []bool{false, true} {
		name := "cancel"
		if commit {
			name = "failed-commit"
		}
		t.Run(name, func(t *testing.T) {
			_, b := pair(t, 0, -1)
			ctx, cancel := context.WithCancel(b.ctx)
			defer cancel()
			const total = 16*chunkSize + 1
			o := &offer{pin: b.cfg.Pin("peer"), localID: "test", peer: "peer", meta: message{ID: "checkpoint", Kind: "file", Total: total, SHA256: digest(nil)}, abort: cancel, timer: time.NewTimer(time.Minute)}
			defer o.timer.Stop()
			s := &reception{ctx: ctx, ready: make(chan struct{}), signal: make(chan struct{}, 1), ev: o.event("progress")}
			o.session = s
			b.mu.Lock()
			b.pending[o.meta.ID] = o
			b.mu.Unlock()
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			go func() {
				defer close(done)
				b.runReception(o, s, func(path string, n int64) error {
					close(entered)
					<-release
					return checkpoint(path, n)
				})
			}()
			<-s.ready
			if s.initErr != nil {
				t.Fatal(s.initErr)
			}
			// Sparse fixture: only the first 16 blocks have been verified.
			if err := os.Truncate(s.part, total); err != nil {
				t.Fatal(err)
			}
			b.mu.Lock()
			for i := range 16 {
				s.targets[0].status[i] = 2
			}
			s.prefix = 16
			s.ev.Done = 16 * chunkSize
			s.wake()
			b.mu.Unlock()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("no checkpoint")
			}
			if !b.mu.TryLock() {
				t.Fatal("disk write holds engine lock")
			}
			if commit {
				s.targets[0].status[16] = 2
				s.prefix++
				s.ev.Done = total
			}
			b.mu.Unlock()
			if commit {
				if state, _ := b.requestCommit("peer", o.meta.ID, false, ""); state != "verifying" {
					t.Fatal(state)
				}
			} else if err := b.Cancel(o.localID); err != nil {
				t.Fatal(err)
			}
			if _, ok := writing.Load(s.part); !ok {
				t.Fatal("released live journal")
			}
			if st, err := os.Stat(s.part); err != nil || st.Size() != total {
				t.Fatal("premature cleanup", err)
			}
			close(release)
			select {
			case <-done:
			case <-time.After(6 * time.Second):
				t.Fatal("cleanup hung")
			}
			if _, err := os.Stat(s.part + ".writing"); !os.IsNotExist(err) {
				t.Fatal("journal resurrected", err)
			}
			st, err := os.Stat(s.part)
			if commit {
				if !os.IsNotExist(err) {
					t.Fatal("bad file retained", err)
				}
			} else if err != nil || st.Size() != 16*chunkSize {
				t.Fatal("incorrect cancellation prefix", err)
			}
		})
	}
}
