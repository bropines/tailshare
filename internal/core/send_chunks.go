package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

var errMissingPiece = errors.New("missing cached block")
var errVerifying = errors.New("verifying")

type governor struct {
	mu   sync.Mutex
	next time.Time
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
	timing *blockTiming
}

func (p paced) Read(b []byte) (int, error) {
	g := &p.engine.speed
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	rate := p.engine.cfg.BytesPerSecond
	if rate > 0 {
		b = b[:min(int64(len(b)), max(1, rate/32))]
	}
	var start time.Time
	if p.timing != nil {
		start = time.Now()
	}
	n, err := p.input.Read(b)
	if p.timing != nil {
		d := time.Since(start)
		p.timing.local += d
		if p.timing.disk {
			p.timing.read += d
		} else {
			p.timing.copy += d
		}
	}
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
		errPause := pause(p.ctx, delay)
		if p.timing != nil {
			wait := time.Since(now)
			p.timing.pace += wait
			p.timing.local += wait
		}
		if errPause != nil {
			return 0, errPause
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
	// Rechecking bytes already on disk advances progress without transferring them.
	ev.ETASeconds = 0
	ev.BytesPerSecond = int64(float64(max(0, ev.Done-s.base-ev.ReusedBytes)) / max(.001, now.Sub(s.start).Seconds()))
	if ev.BytesPerSecond > 0 {
		ev.ETASeconds = (ev.Total - ev.Done + ev.BytesPerSecond - 1) / ev.BytesPerSecond
	}
	return true
}

func terminalTransferError(err error) bool {
	return errors.Is(err, ErrFile) || errors.Is(err, ErrClosed) || errors.Is(err, ErrRejected) || errors.Is(err, ErrUntrusted) || errors.Is(err, ErrProtocol) || errors.Is(err, ErrExpired)
}

func retry(ctx context.Context, fn func() error) error {
	delay := 250 * time.Millisecond
	var lost, verified time.Time
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := fn()
		switch {
		case err == nil || terminalTransferError(err):
			return err
		case errors.Is(err, errVerifying):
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

// Distinguish a failing or truncated local source from a socket failure.
// Request.Write may wrap either in the same kind of error.
type blockReader struct {
	input  io.Reader
	left   int64
	failed bool
}

func (r *blockReader) Read(b []byte) (int, error) {
	n, err := r.input.Read(b)
	r.left -= int64(n)
	if err != nil && (err != io.EOF || r.left != 0) {
		r.failed = true
	}
	return n, err
}

// blockTiming measures only the last attempt. Time waiting for a slot and
// retry backoff never enter a controller sample.
type blockTiming struct {
	feedback                   int
	prepare, local, exchange   time.Duration
	queue, read, hash, serial  time.Duration
	pace, encode, copy         time.Duration
	write, ack, retryCost      time.Duration
	disk, encoded, minimumUnit bool
	busy                       int
	payload                    int64
	reused                     bool
	retries                    int
}

func (c *streamController) observe(epoch int, n int64, t blockTiming) {
	// A cache hit or a tiny compressed payload tells us nothing about
	// sustained bulk capacity. Never train on backoff or a busy peer.
	if t.reused || t.retries > 0 || t.busy > 0 || t.pace > 0 {
		return
	}
	if t.payload > 0 || t.encoded {
		n = t.payload
	}
	// A 256 KiB block can be an entire negotiated bulk unit on resume.
	if !c.tiny && (n < smallFile || n == smallFile && !t.minimumUnit) {
		return
	}
	remote := t.exchange - t.local
	// A source-bound block is not evidence that the path could use more
	// connections, or that it stalled. Tiny batches amortize fixed costs.
	if !c.tiny && (t.prepare+t.local >= remote || t.queue >= remote) {
		// In a probe, return to the last useful window if work is
		// already queued locally. This is not a transport failure.
		if c.previous != 0 && epoch == c.epoch {
			c.reset(c.previous, 3)
		}
		return
	}
	c.ackPrepared(epoch, n, remote, t.serial)
}

func (e *Engine) uploadBlock(ctx context.Context, peer, id string, b block, src source, failed func()) (blockTiming, error) {
	var timing blockTiming
	// Workers hash immutable buffers in parallel with the next ordered
	// whole-file read. Reuse this sum across attempts and resume probes.
	var hashCost, hashQueue time.Duration
	if src.buffer != nil && src.inlineHash == "" {
		before := time.Now()
		if r := e.cfg.Resources; r != nil {
			if err := r.hash(ctx, e.ctx); err != nil {
				return timing, err
			}
			hashQueue = time.Since(before)
		}
		started := time.Now()
		src.inlineHash = digest(src.buffer)
		hashCost = time.Since(started)
		if r := e.cfg.Resources; r != nil {
			r.releaseHash()
		}
	}
	first := time.Now()
	attempt := func(req *message) error {
		queued := time.Now()
		small := src.inline != "" || src.info.Size() <= smallFile
		release, err := e.uploads.acquire(ctx, e.cfg.MaxStreams, small)
		if err != nil {
			return err
		}
		defer release()
		// Independent tiny windows and different peers still share the
		// host's thermal ceiling. Return this slot before every retry.
		if r := e.cfg.Resources; r != nil {
			if err := r.acquireUpload(ctx, e.ctx, small); err != nil {
				return err
			}
			defer r.releaseUpload()
		}
		start := time.Now()
		var input io.ReadSeeker
		sum := src.inlineHash
		if src.buffer != nil {
			input = bytes.NewReader(src.buffer)
		} else if src.inline != "" {
			if b.offset != 0 || b.n != int64(len(src.inline)) {
				return ErrFile
			}
			input = strings.NewReader(src.inline)
		} else {
			f, closeFile, err := src.open()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err == ErrClosed {
					return err
				}
				return ErrFile
			}
			defer closeFile()
			if !src.unchanged(f) {
				return ErrFile
			}
			sum, err = src.blockHash(ctx, e, f, b)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err == ErrClosed {
					return err
				}
				return ErrFile
			}
			if !src.unchanged(f) {
				return ErrFile
			}
			input = io.NewSectionReader(f, b.offset, b.n)
		}
		route := fmt.Sprintf("%s%s/%d/%d/%s", chunks, id, b.index, b.offset, sum)
		timing = blockTiming{prepare: time.Since(start), retries: timing.retries, busy: timing.busy,
			queue: start.Sub(queued), disk: src.buffer == nil && src.inline == ""}
		if timing.busy+timing.retries > 0 {
			timing.retryCost = queued.Sub(first)
		}
		if e.cfg.Diagnostics || e.cfg.ReceiverFeedback || e.cfg.OnBlockACK != nil {
			req.timing = &timing
		}
		reader := &blockReader{input: input, left: b.n}
		p := paced{ctx, e, reader, &timing}
		start = time.Now()
		if src.probe {
			req.Total, req.payload = 0, strings.NewReader("")
			timing.payload = req.Total
			err = e.exchange(ctx, peer, "PUT", route, req, "stored")
			if err != errMissingPiece {
				timing.reused = err == nil
				timing.exchange = time.Since(start)
				return err
			}
			req.reused = false
		}
		req.Total, req.payload = b.n, p
		if src.codec && e.cfg.Resources.compressionAllowed() {
			before := time.Now()
			coding, payload, release, err := encodeBlock(input, b.n, sum, e.cfg.Resources)
			timing.encode = time.Since(before)
			timing.local += timing.encode
			if release != nil {
				defer release()
			}
			if err != nil {
				return ErrFile
			}
			if coding != "" {
				timing.encoded = true
				route += "/" + coding
				req.Total, req.payload = int64(len(payload)), bytes.NewReader(payload)
			}
		}
		timing.payload = req.Total
		err = e.exchange(ctx, peer, "PUT", route, req, "stored")
		timing.exchange = time.Since(start)
		if reader.failed {
			return ErrFile
		}
		return err
	}
	failedBefore := false
	err := retry(ctx, func() error {
		var req message
		err := attempt(&req)
		// An idle socket can expire between checkout and the PUT. Repeat
		// this idempotent block once with a new reader and a fresh dial.
		if req.reused && !terminalTransferError(err) && staleSocket(err) && ctx.Err() == nil && e.ctx.Err() == nil {
			timing.retries++
			err = attempt(&message{fresh: true})
		}
		if err == nil || terminalTransferError(err) {
			return err
		}
		if errors.Is(err, ErrBusy) {
			timing.busy++
			return err
		}
		// A rejected PUT may close TCP before the sender finishes writing.
		// Distinguish a retired receiver from a temporary connection failure.
		if src.sparse && failedBefore && ctx.Err() == nil && e.ctx.Err() == nil {
			if status := e.exchange(ctx, peer, "GET", sessionStatus+id, nil, "active"); status == ErrExpired {
				return status
			}
		}
		timing.retries++
		failedBefore = true
		if failed != nil && ctx.Err() == nil && e.ctx.Err() == nil {
			failed()
			failed = nil
		}
		return err
	})
	timing.hash += hashCost
	timing.queue += hashQueue
	return timing, err
}

func (e *Engine) sendChunks(parent context.Context, peer string, m message, sources []source, list []entry) (result error) {
	ctx, cancel := context.WithCancel(parent)
	var pool *chunkPool
	if m.Reuse {
		pool = &chunkPool{peer: peer, id: m.ID}
		ctx = context.WithValue(ctx, chunkPoolKey{}, pool)
		defer pool.close()
	}
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	defer func() {
		if result != nil && e.ctx.Err() == nil {
			if m.sparse && context.Cause(parent) == errDiscardCause {
				short, stop := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
				defer stop()
				_ = e.exchange(short, peer, "POST", discard+m.ID, nil, "cancelled")
			} else {
				e.stopUpload(parent, peer, m.ID)
			}
		}
	}()
	var deferred *fileDigest
	if m.ResumeKey != "" {
		var err error
		deferred, err = e.startDigest(ctx, sources[0], m.Offset)
		if err != nil {
			return err
		}
	}
	ev := (&offer{peer: peer, meta: m, localID: m.ID}).event("progress")
	ev.Outgoing = true
	ev.Tag, _ = parent.Value(tagKey{}).(string)
	ev.BlockBytes = m.unit()
	ev.Done = m.Offset
	sample := speedSample{start: time.Now(), base: m.Offset}
	var diag TransferDiagnostics
	var waiting time.Time
	type response struct {
		epoch   int
		failure bool
		n       int64
		timing  blockTiming
		err     error
	}
	limit := streamBudget(e.cfg, m.Streams)
	results := make(chan response, limit)
	flow := e.windows.join(peer, limit, list)
	candidates := pieceMap{Bits: m.candidates}
	ordinal := 0
	i, off, active := 0, m.Offset, 0
	for i < len(list) || active > 0 {
		var ready <-chan struct{}
		for result == nil && active < limit && i < len(list) {
			if off >= list[i].Total {
				i++
				off = 0
				continue
			}
			epoch, wait := flow.reserveCapped(e.dispatchLimit(deferred != nil, m.unit()))
			if wait != nil {
				if e.cfg.Diagnostics && waiting.IsZero() {
					waiting = time.Now()
				}
				ready = wait
				break
			}
			if !waiting.IsZero() {
				diag.WindowWait += time.Since(waiting)
				waiting = time.Time{}
			}
			b := block{i, off, min(m.unit(), list[i].Total-off)}
			off += b.n
			src := sources[b.index]
			var release func()
			var preparation blockTiming
			if deferred != nil {
				start := time.Now()
				var err error
				src, release, err = deferred.readMeasured(ctx, e, b, &preparation)
				if err != nil {
					flow.complete(epoch, 0, blockTiming{}, false)
					result = err
					cancel()
					break
				}
				preparation.serial = max(0, time.Since(start)-preparation.queue)
			}
			src.codec = m.codec && !flow.skipCodec
			src.sparse = m.sparse
			src.probe = candidates.has(ordinal)
			ordinal++
			active++
			go func() {
				timing, err := e.uploadBlock(ctx, peer, m.ID, b, src, func() {
					results <- response{epoch: epoch, failure: true}
				})
				if release != nil {
					release()
				}
				timing.minimumUnit = m.unit() == smallFile
				timing.prepare += preparation.serial
				timing.serial = preparation.serial
				timing.queue += preparation.queue
				timing.read += preparation.read
				timing.hash += preparation.hash
				results <- response{epoch: epoch, n: b.n, timing: timing, err: err}
			}()
		}
		if active == 0 && ready == nil {
			break
		}
		var r response
		if ready != nil {
			select {
			case <-ready:
				continue
			case <-ctx.Done():
				flow.stopWaiting()
				result = ctx.Err()
				continue
			case r = <-results:
			}
		} else {
			r = <-results
		}
		if r.failure {
			flow.failure(r.epoch)
			pool.trim(0)
			continue
		}
		active--
		lanes := flow.complete(r.epoch, r.n, r.timing, result == nil && r.err == nil)
		if result != nil {
			continue
		}
		if r.err != nil {
			result = r.err
			cancel()
			continue
		}
		pool.trim(lanes)
		ev.Done += r.n
		ev.PayloadBytes += r.timing.payload
		ev.Window = lanes
		ev.Retries += r.timing.retries
		if r.timing.reused {
			ev.ReusedBytes += r.n
		}
		if e.cfg.Diagnostics {
			diag.record(r.timing)
		}
		if sample.update(&ev) {
			if e.cfg.Diagnostics {
				snapshot := diag
				snapshot.Elapsed = sample.last.Sub(sample.start)
				ev.Diagnostics = &snapshot
			}
			e.mu.Lock()
			if e.ctx.Err() == nil {
				e.cfg.Event(ev)
			}
			e.mu.Unlock()
		}
	}
	flow.leave()
	if result != nil {
		return result
	}
	if pool != nil {
		pool.close()
	}
	path := finish + m.ID
	if deferred != nil {
		if !deferred.source.unchanged(deferred.source.file) {
			return ErrFile
		}
		path += "/" + deferred.sum()
	}
	return retry(ctx, func() error { return e.exchange(ctx, peer, "POST", path, nil, "delivered") })
}

func (e *Engine) stopUpload(parent context.Context, peer, id string) {
	short, done := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
	defer done()
	_ = e.exchange(short, peer, "POST", abort+id, nil, "cancelled")
}

// A fast send keeps one immutable buffer per request until the ACK.
// Do not fill the dispatch queue with work that cannot hold a buffer.
func (e *Engine) dispatchLimit(fast bool, unit int64) int {
	r := e.cfg.Resources
	if r == nil {
		return StreamLimit
	}
	s := r.Stats()
	if fast {
		return min(s.StreamLimit, int(s.BufferLimit/unit))
	}
	return s.StreamLimit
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
