package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

var errVerifying = errors.New("verifying")

type governor struct {
	mu     sync.Mutex
	next   time.Time
	urgent atomic.Int32
}

func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type paced struct {
	ctx    context.Context
	engine *Engine
	input  io.Reader
	small  bool
}

func (p paced) Read(b []byte) (int, error) {
	g := &p.engine.speed
	if !p.small && g.urgent.Load() > 0 {
		if err := pause(p.ctx, 15*time.Millisecond); err != nil {
			return 0, err
		}
	}
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	rate := p.engine.cfg.BytesPerSecond
	if rate > 0 {
		b = b[:min(int64(len(b)), max(1, rate/32))]
	}
	n, err := p.input.Read(b)
	if n > 0 && rate > 0 {
		g.mu.Lock()
		now := time.Now()
		// Allow at most 10 ms of burst to amortize coarse OS timers.
		if floor := now.Add(-10 * time.Millisecond); g.next.Before(floor) {
			g.next = floor
		}
		g.next = g.next.Add(time.Duration(int64(n) * int64(time.Second) / rate))
		delay := g.next.Sub(now)
		g.mu.Unlock()
		if delay <= 0 {
			return n, err
		}
		if e := pause(p.ctx, delay); e != nil {
			return 0, e
		}
	}
	return n, err
}

type speedSample struct {
	start, last time.Time
	base        int64
}

func (s *speedSample) update(ev *Event) bool {
	now := time.Now()
	if now.Sub(s.last) < 150*time.Millisecond && ev.Done != ev.Total {
		return false
	}
	s.last = now
	ev.BytesPerSecond = int64(float64(ev.Done-s.base) / max(.001, now.Sub(s.start).Seconds()))
	if ev.BytesPerSecond > 0 {
		ev.ETASeconds = (ev.Total - ev.Done + ev.BytesPerSecond - 1) / ev.BytesPerSecond
	}
	return true
}

func retry(ctx context.Context, fn func() error) error {
	delay := 250 * time.Millisecond
	var lost, verified time.Time
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := fn()
		switch err {
		case nil, ErrFile, ErrClosed, ErrRejected, ErrUntrusted, ErrProtocol, ErrExpired:
			return err
		case errVerifying:
			lost = time.Time{}
			if verified.IsZero() {
				verified = time.Now()
				delay = 100 * time.Millisecond
			}
			if time.Since(verified) > 24*time.Hour {
				return ErrExpired
			}
		default:
			if lost.IsZero() {
				lost = time.Now()
			}
			if time.Since(lost) > 90*time.Second {
				return err
			}
		}
		if err := pause(ctx, delay); err != nil {
			return err
		}
		delay = min(4*time.Second, 2*delay)
	}
}

type block struct {
	index     int
	offset, n int64
}

func (e *Engine) uploadBlock(ctx context.Context, peer, id string, b block, src source) error {
	// Limit descriptors and hashing buffers across concurrent jobs.
	select {
	case e.uploads <- struct{}{}:
		defer func() { <-e.uploads }()
	case <-ctx.Done():
		return ctx.Err()
	}
	f, release, err := src.open()
	if err != nil {
		return err
	}
	defer release()
	if !src.unchanged(f) {
		return ErrFile
	}
	sum, err := e.fileHash(ctx, io.NewSectionReader(f, b.offset, b.n))
	if err != nil {
		return err
	}
	route := fmt.Sprintf("%s%s/%d/%d/%s", chunks, id, b.index, b.offset, sum)
	small := src.info.Size() <= 256<<10
	if small {
		e.speed.urgent.Add(1)
		defer e.speed.urgent.Add(-1)
	}
	return retry(ctx, func() error {
		if !src.unchanged(f) {
			return ErrFile
		}
		p := paced{ctx, e, io.NewSectionReader(f, b.offset, b.n), small}
		return e.exchange(ctx, peer, "PUT", route, &message{Total: b.n, payload: p}, "stored")
	})
}
func (e *Engine) sendChunks(parent context.Context, peer string, m message, sources []source, list []entry) (result error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	defer func() {
		if result != nil && e.ctx.Err() == nil {
			e.stopUpload(parent, peer, m.ID)
		}
	}()
	ev := (&offer{peer: peer, meta: m, localID: m.ID}).event("progress")
	ev.Outgoing = true
	ev.Tag, _ = parent.Value(tagKey{}).(string)
	ev.Done = m.Offset
	sample := speedSample{start: time.Now(), base: m.Offset}
	type response struct {
		n       int64
		elapsed time.Duration
		err     error
	}
	limit := streamBudget(e.cfg, m.Streams)
	results := make(chan response, limit)
	// Ramp up on acknowledgements, back off on stalled lanes. Small batches
	// start with parallel files. The sorted manifest puts tiny items first.
	lanes := min(limit, 4, len(list))
	if e.cfg.BytesPerSecond > 0 && e.cfg.BytesPerSecond < 1<<20 {
		lanes = 1
	}
	i, off, active := 0, m.Offset, 0
	for i < len(list) || active > 0 {
		for result == nil && active < lanes && i < len(list) {
			if off >= list[i].Total {
				i++
				off = 0
				continue
			}
			b := block{i, off, min(chunkSize, list[i].Total-off)}
			off += b.n
			active++
			go func() {
				start := time.Now()
				err := e.uploadBlock(ctx, peer, m.ID, b, sources[b.index])
				results <- response{b.n, time.Since(start), err}
			}()
		}
		if active == 0 {
			break
		}
		r := <-results
		active--
		if result != nil {
			continue
		}
		if r.err != nil {
			result = r.err
			cancel()
			continue
		}
		if r.elapsed > 5*time.Second {
			lanes = max(1, lanes/2)
		} else if e.cfg.BytesPerSecond == 0 || e.cfg.BytesPerSecond >= 1<<20 {
			lanes = min(limit, lanes+1)
		}
		ev.Done += r.n
		if sample.update(&ev) {
			e.mu.Lock()
			if e.ctx.Err() == nil {
				e.cfg.Event(ev)
			}
			e.mu.Unlock()
		}
	}
	if result != nil {
		return result
	}
	return retry(ctx, func() error { return e.exchange(ctx, peer, "POST", finish+m.ID, nil, "delivered") })
}

func (e *Engine) stopUpload(parent context.Context, peer, id string) {
	short, done := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
	defer done()
	_ = e.exchange(short, peer, "POST", abort+id, nil, "cancelled")
}

// P4 peers accept four requests and omit streams. A configured rate cap
// also bounds in-flight data so slow links do not queue minutes of work.
func streamBudget(c Config, remote int) int {
	if remote == 0 {
		remote = 4
	}
	n := min(c.MaxStreams, remote)
	if c.BytesPerSecond > 0 {
		n = min(n, int(max(int64(1), c.BytesPerSecond/(8<<20))))
	}
	return n
}
