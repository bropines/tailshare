package core

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type slotResult struct {
	id      int
	release func()
	err     error
}

func (s *uploadSlots) waitForQueue(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		count := s.small.Len() + s.large.Len()
		s.mu.Unlock()
		if count == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued %d, want %d", count, n)
		}
		runtime.Gosched()
	}
}

func (s *uploadSlots) assertEmpty(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != 0 || s.burst != 0 || s.small.Len() != 0 || s.large.Len() != 0 {
		t.Fatalf("active=%d small=%d large=%d burst=%d", s.active, s.small.Len(), s.large.Len(), s.burst)
	}
}

func TestUploadSlotsFairFIFO(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var s uploadSlots
	release, err := s.acquire(ctx, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan slotResult, 11)
	for id := range 11 {
		go func() {
			r, err := s.acquire(ctx, 1, id >= 3)
			got <- slotResult{id, r, err}
		}()
		s.waitForQueue(t, id+1)
	}
	for _, want := range []int{3, 4, 5, 0, 6, 7, 8, 1, 9, 10, 2} {
		release()
		release() // stale callback must not grant an extra slot
		select {
		case result := <-got:
			if result.err != nil || result.id != want {
				t.Fatalf("grant %d, want %d, err=%v", result.id, want, result.err)
			}
			release = result.release
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	release()
	s.assertEmpty(t)
}

func TestUploadSlotsCancel(t *testing.T) {
	var s uploadSlots
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	for _, limit := range []int{-1, 0, 33} {
		if r, err := s.acquire(ctx, limit, true); err == nil || r != nil {
			t.Fatalf("accepted limit %d", limit)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if r, err := s.acquire(cancelled, 1, true); err != context.Canceled || r != nil {
		t.Fatal("cancelled context acquired a free slot")
	}
	for _, small := range []bool{false, true} {
		release, err := s.acquire(ctx, 1, false)
		if err != nil {
			t.Fatal(err)
		}
		wait, cancel := context.WithCancel(ctx)
		result := make(chan slotResult, 1)
		go func() {
			r, err := s.acquire(wait, 1, small)
			result <- slotResult{release: r, err: err}
		}()
		s.waitForQueue(t, 1)
		cancel()
		select {
		case got := <-result:
			if got.release != nil || got.err != context.Canceled {
				t.Fatal("queued waiter was not cancelled", got.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		s.waitForQueue(t, 0)
		release()
		s.assertEmpty(t)
	}
}

func TestUploadSlotsRace(t *testing.T) {
	ctx, done := context.WithTimeout(context.Background(), 15*time.Second)
	defer done()
	for _, limit := range []int{1, 2, 7, StreamLimit} {
		var s uploadSlots
		var active atomic.Int32
		var wg sync.WaitGroup
		var holders []func()
		for range limit {
			release, err := s.acquire(ctx, limit, false)
			if err != nil {
				t.Fatal(err)
			}
			holders = append(holders, release)
		}
		const count = 192
		start := make(chan struct{})
		for i := range count {
			wait, cancel := context.WithCancel(ctx)
			wg.Add(2)
			go func() {
				defer wg.Done()
				defer cancel()
				release, err := s.acquire(wait, limit, i%2 == 0)
				if err != nil {
					if err != context.Canceled || i%3 == 0 || release != nil {
						t.Errorf("unexpected cancellation %d: %v", i, err)
					}
					return
				}
				if active.Add(1) > int32(limit) {
					t.Errorf("exceeded %d slots", limit)
				}
				runtime.Gosched()
				active.Add(-1)
				release()
			}()
			go func() {
				defer wg.Done()
				<-start
				if i%3 != 0 {
					cancel()
				}
			}()
		}
		s.waitForQueue(t, count)
		for _, release := range holders {
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					release()
				}()
			}
		}
		close(start)
		wg.Wait()
		s.assertEmpty(t)
	}
}
