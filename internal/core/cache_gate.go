package core

import (
	"context"
	"sync"
)

// cacheGate bounds payloads being loaded, independently of the LRU for
// retained entries. Allow one oversize extent alone to guarantee progress.
type cacheGate struct {
	mu      sync.Mutex
	used    int64
	active  int
	changed chan struct{}
}

func (g *cacheGate) acquire(ctx, engine context.Context, n int64, limit func() (int64, int)) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if engine.Err() != nil {
			return ErrClosed
		}
		g.mu.Lock()
		bytes, slots := limit()
		if g.active == 0 || g.active < slots && g.used+n <= bytes {
			g.used += n
			g.active++
			g.mu.Unlock()
			return nil
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-engine.Done():
			return ErrClosed
		case <-changed:
		}
	}
}
func (g *cacheGate) release(n int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	g.used -= n
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

func (c *SmartReader) flightLimit() (int64, int) {
	c.mu.Lock()
	n := c.ram.limit
	c.mu.Unlock()
	if n == 0 {
		n = 4 * maxExtent
	}
	return n, 4
}
func (r *ResourceBudget) cacheLimit() (int64, int) {
	s := r.Stats()
	n := s.BufferLimit
	if r.limits.DriveRAMBytes != 0 {
		n = min(n, s.DriveRAMLimit)
	}
	return n, s.StreamLimit
}
