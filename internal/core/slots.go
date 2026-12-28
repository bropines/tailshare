package core

import (
	"container/list"
	"context"
	"fmt"
	"sync"
)

// One limiter per engine. All callers use the engine's fixed MaxStreams.
// A release hands its slot directly to a waiter, so a new caller cannot
// overtake a queued peer. Each class is FIFO; when both are waiting, at
// least one in every four grants goes to a large transfer.
type uploadSlots struct {
	mu           sync.Mutex
	active       int
	small, large list.List // chan struct{} closed on grant, under mu
	burst        int
}

const smallBurst = 3

func (s *uploadSlots) acquire(ctx context.Context, limit int, small bool) (func(), error) {
	if limit < 1 || limit > StreamLimit {
		return nil, fmt.Errorf("upload limit must be between 1 and %d", StreamLimit)
	}
	s.mu.Lock()
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.active < limit {
		s.active++
		s.mu.Unlock()
		return sync.OnceFunc(s.release), nil
	}

	q := &s.large
	if small {
		q = &s.small
	}
	ready := make(chan struct{})
	entry := q.PushBack(ready)
	s.mu.Unlock()

	select {
	case <-ready:
		// If cancellation raced with the grant, return the slot immediately.
		if err := ctx.Err(); err != nil {
			s.release()
			return nil, err
		}
		return sync.OnceFunc(s.release), nil
	case <-ctx.Done():
		s.mu.Lock()
		select {
		case <-ready:
			// A release already removed our entry and transferred ownership.
			s.passLocked()
		default:
			q.Remove(entry)
			if s.large.Len() == 0 {
				s.burst = 0
			}
		}
		s.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (s *uploadSlots) release() {
	s.mu.Lock()
	s.passLocked()
	s.mu.Unlock()
}

func (s *uploadSlots) passLocked() {
	switch {
	case s.small.Len() > 0 && (s.large.Len() == 0 || s.burst < smallBurst):
		if s.large.Len() > 0 {
			s.burst++
		}
		close(s.small.Remove(s.small.Front()).(chan struct{}))
	case s.large.Len() > 0:
		s.burst = 0
		close(s.large.Remove(s.large.Front()).(chan struct{}))
	default:
		s.active--
	}
}
