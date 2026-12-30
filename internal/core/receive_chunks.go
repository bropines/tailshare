package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type receipt struct {
	peer, pin, state, final string
	until                   time.Time
}
type target struct {
	ordinal    int
	path, hash string
	total      int64
	status     []byte // 0 missing, 1 writing, 2 verified
}
type reception struct {
	eventMu       sync.Mutex // acquired under Engine.mu, released without it
	basis         *os.File
	basisHints    []bool
	sparse, codec bool
	pieces        *pieceMap
	available     []byte
	updated       int64
	final         string
	reuse         bool
	ctx           context.Context
	ready         chan struct{}
	initErr       error
	base          int64
	part          string
	batch         bool
	targets       []target
	// The following state and all status bytes are guarded by Engine.mu.
	prefix         int64
	active         int
	commit, closed bool
	last           time.Time
	signal         chan struct{}
	ev             Event
	sample         speedSample
}

func (s *reception) wake() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}
func (e *Engine) startReception(o *offer, basis *os.File) {
	ctx, cancel := context.WithCancel(e.ctx)
	s := &reception{basis: basis, codec: o.meta.codec, reuse: o.meta.Reuse, ctx: ctx, ready: make(chan struct{}), batch: o.meta.Kind == "batch", signal: make(chan struct{}, 1), ev: o.event("progress")}
	o.session = s
	o.abort = cancel
	// Register under e.mu before Close can remove the offer. Even a
	// cancelled receiver may still be flushing its recovery map.
	e.finalizers.Go(func() { e.runReception(o, s, checkpoint) })
}

func (e *Engine) setup(o *offer, s *reception) error {
	if s.sparse {
		return e.setupPieces(o, s)
	}
	m := o.meta
	list := m.Entries
	if s.batch {
		if err := os.Mkdir(s.part, 0700); err != nil {
			return err
		}
	} else {
		s.base = e.resumeOffset(o)
		list = []entry{{Total: m.Total, SHA256: m.SHA256}}
	}
	for _, en := range list {
		if s.ctx.Err() != nil {
			return ErrClosed
		}
		p := s.part
		if s.batch {
			p = filepath.Join(s.part, filepath.FromSlash(en.Name))
			dir := filepath.Dir(p)
			if en.Dir {
				dir = p
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
		}
		var status []byte
		if !en.Dir {
			if s.base == 0 {
				if !s.batch {
					if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
						return err
					}
				}
				f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
				if err != nil {
					return err
				}
				if err = f.Close(); err != nil {
					return err
				}
			}
			status = make([]byte, (en.Total-s.base+chunkSize-1)/chunkSize)
		}
		s.targets = append(s.targets, target{path: p, hash: en.SHA256, total: en.Total, status: status})
	}
	if !s.batch {
		if err := checkpoint(s.part, s.base); err != nil {
			return err
		}
	}
	s.ev.Done = s.base
	s.last = time.Now()
	s.sample = speedSample{start: s.last, base: s.base}
	return nil
}
func (e *Engine) runReception(o *offer, s *reception, save func(string, int64) error) {
	defer o.abort()
	id := o.meta.ID
	s.part = filepath.Join(e.cfg.ReceiveDir, "."+o.localID+".batch")
	s.sparse = o.meta.sparse && o.meta.Total > 0 && (s.batch || e.resumeOffset(o) == 0)
	if s.sparse {
		s.part = e.piecePath(o)
	} else if !s.batch {
		s.part = e.partPath(o)
	}
	owned := false
	if s.basis != nil && sameBasis(s.basis, s.part) {
		s.initErr = ErrFile
	} else if _, busy := writing.LoadOrStore(s.part, true); busy {
		s.initErr = ErrBusy
	} else {
		owned = true
		defer func() {
			if owned {
				writing.Delete(s.part)
			}
		}()
		if !e.reserve(s.part, o.meta.Total) {
			s.initErr = ErrBusy
		} else {
			defer e.release(s.part)
			s.initErr = e.setup(o, s)
			if s.initErr == nil {
				s.hintBasis()
			}
			if s.batch && !s.sparse {
				defer os.RemoveAll(s.part)
			}
		}
	}
	close(s.ready)
	if s.initErr != nil {
		e.mu.Lock()
		cancelled, discard := o.cancelled, o.discard
		e.mu.Unlock()
		if discard && owned && s.sparse {
			_, _ = removePieces(s.part)
		}
		kind := "failed"
		if cancelled {
			kind = "cancelled"
		}
		e.expire(id, o, kind)
		return
	}
	if !s.batch && s.pieces == nil {
		defer os.Remove(s.part + ".writing")
	}
	e.waitForChunks(s, save)
	success := s.commit && s.ctx.Err() == nil && e.verify(s)
	if !success && s.pieces != nil {
		p := s.snapshot()
		_ = p.save(s.part)
	}
	if !success && !s.batch && s.pieces == nil {
		if s.commit && s.ctx.Err() == nil {
			os.Remove(s.part)
		} else {
			// Keep only a contiguous verified prefix after cancellation.
			n := s.base
			for _, state := range s.targets[0].status {
				if state != 2 {
					break
				}
				n += chunkSize
			}
			_ = os.Truncate(s.part, min(n, o.meta.Total))
		}
	}
	dst := filepath.Join(e.cfg.ReceiveDir, o.localID+".bin")
	var journal string
	var published bool
	var journalErr error
	if success && e.cfg.ReceiptDir != "" {
		journal, journalErr = e.stageReceipt(o, s.final, dst)
	}
	allowed := success && journalErr == nil && e.admits(o)
	e.mu.Lock()
	if s.pieces != nil && (o.discard || (!success && s.commit && s.ctx.Err() == nil)) {
		e.mu.Unlock()
		_, _ = removePieces(s.part)
		e.mu.Lock()
	}
	if o.discard && !s.batch && s.pieces == nil {
		_, _ = removePartial(s.part)
	}
	if e.pending[id] != o {
		e.mu.Unlock()
		if journal != "" {
			e.finishReceipt(journal, false)
		}
		return
	}
	delete(e.pending, id)
	state := "failed"
	ev := o.event(state)
	if o.cancelled {
		ev.Type = "cancelled"
	} else if allowed && s.ctx.Err() == nil && o.pin == e.cfg.Pin(o.peer) && os.Rename(s.part, dst) == nil {
		published = true
		if s.pieces != nil {
			_ = os.Remove(s.part + ".map")
		}
		ev.Type = "received"
		ev.Path = dst
		ev.Done = ev.Total
		state = "delivered"
	}
	if journal != "" {
		// During the flush duplicate finish calls must wait, and a host
		// must not yet see a receipt or move the payload.
		e.completed[id] = receipt{o.peer, o.pin, "verifying", s.final, time.Now().Add(2 * time.Minute)}
		e.mu.Unlock()
		e.finishReceipt(journal, published)
		e.mu.Lock()
	}
	now := time.Now()
	for k, r := range e.completed {
		if !r.until.After(now) {
			delete(e.completed, k)
		}
	}
	e.completed[id] = receipt{o.peer, o.pin, state, s.final, now.Add(2 * time.Minute)}
	writing.Delete(s.part)
	owned = false
	s.eventMu.Lock()
	e.mu.Unlock()
	e.cfg.Event(ev)
	s.eventMu.Unlock()
}

// The reception owner is the only journal writer. Chunk workers can
// advance the verified prefix during I/O, coalescing any missed boundaries.
// The same owner finalizes .part only after this loop returns.
func (e *Engine) waitForChunks(s *reception, save func(string, int64) error) {
	timer := time.NewTimer(3 * time.Minute)
	defer timer.Stop()
	var checkpointed int64
	lastSave := time.Now()
	for {
		e.mu.Lock()
		stopped := s.ctx.Err() != nil
		if s.pieces != nil && !stopped && s.updated > 0 && (s.updated >= 64<<20 || time.Since(lastSave) >= 4*time.Second) {
			lastSave = time.Now()
			p := s.snapshot()
			s.updated = 0
			e.mu.Unlock()
			_ = p.save(s.part)
			continue
		}
		if s.pieces == nil && !s.batch && !stopped && s.prefix/16 > checkpointed/16 {
			checkpointed = s.prefix
			offset := min(s.targets[0].total, s.base+checkpointed*chunkSize)
			e.mu.Unlock()
			// Best effort, as before. After a crash an incomplete journal
			// causes recovery to fall back to a smaller verified prefix.
			_ = save(s.part, offset)
			continue
		}
		left := 3*time.Minute - time.Since(s.last)
		if s.updated > 0 {
			left = min(left, max(time.Second, 4*time.Second-time.Since(lastSave)))
		}
		if s.active == 0 && (stopped || s.commit || left <= 0) {
			s.closed = true
			e.mu.Unlock()
			break
		}
		e.mu.Unlock()
		if stopped {
			<-s.signal
			continue
		}
		timer.Reset(max(time.Second, left))
		select {
		case <-s.ctx.Done():
		case <-s.signal:
		case <-timer.C:
		}
	}
}

func (e *Engine) verify(s *reception) bool {
	// Keep host callbacks serial. Two lanes bound outstanding disk flushes.
	if s.batch && len(s.targets) > 1 && e.cfg.ParallelSync && e.cfg.MarkFile == nil && !e.cfg.LowPower && e.cfg.Resources.streamLimit() > 2 && e.cfg.MaxStreams != 1 {
		ctx, cancel := context.WithCancel(s.ctx)
		defer cancel()
		lane := func(start int) bool {
			for i := start; i < len(s.targets); i += 2 {
				t := s.targets[i]
				if ctx.Err() != nil || (t.hash != "" && !e.verifyTarget(ctx, t, false)) {
					cancel()
					return false
				}
			}
			return true
		}
		done := make(chan bool, 1)
		go func() { done <- lane(1) }()
		ok := lane(0)
		return <-done && ok
	}
	for _, t := range s.targets {
		if t.hash == "" {
			if !s.batch {
				return false
			}
			continue
		}
		if !e.verifyTarget(s.ctx, t, !s.batch) {
			return false
		}
	}
	return true
}
func (e *Engine) session(peer, id string) *reception {
	o := e.pending[id]
	if o == nil || o.peer != peer || o.pin != e.cfg.Pin(peer) || o.session == nil {
		return nil
	}
	s := o.session
	select {
	case <-s.ready:
		if s.initErr == nil && s.ctx.Err() == nil {
			return s
		}
	default:
	}
	return nil
}

// Wait for the receipt on the committing connection. For large files,
// a bounded long poll keeps both HTTP deadlines and trust checks active.
func (e *Engine) endSession(peer, pin, id string, cancel bool) string {
	var final string
	if !cancel {
		if key, sum, ok := strings.Cut(id, "/"); ok {
			if !validDigest(sum) {
				return "failed"
			}
			id, final = key, sum
		}
	}
	state, done := e.requestPinnedCommit(peer, pin, id, cancel, final)
	if done == nil {
		if !cancel && state == "failed" && e.cfg.ReceiptDir != "" && e.deliveryState(peer, pin, id, &final) == "confirmed" {
			return "delivered"
		}
		return state
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		e.mu.Lock()
		defer e.mu.Unlock()
		if r, ok := e.completed[id]; ok && r.peer == peer && r.pin == pin && pin == e.cfg.Pin(peer) && r.final == final && r.until.After(time.Now()) {
			return r.state
		}
		return "failed"
	case <-timer.C:
		return "verifying"
	}
}
func (e *Engine) requestCommit(peer, id string, cancel bool, final string) (string, <-chan struct{}) {
	return e.requestPinnedCommit(peer, e.cfg.Pin(peer), id, cancel, final)
}

func (e *Engine) requestPinnedCommit(peer, pin, id string, cancel bool, final string) (string, <-chan struct{}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if pin == "" || pin != e.cfg.Pin(peer) || e.ctx.Err() != nil {
		return "failed", nil
	}
	s := e.session(peer, id)
	if s == nil {
		if r, ok := e.completed[id]; ok && r.peer == peer && r.pin == pin && pin == e.cfg.Pin(peer) && r.final == final && time.Now().Before(r.until) {
			return r.state, nil
		}
		return "failed", nil
	}
	if e.pending[id].pin != pin {
		return "failed", nil
	}
	if cancel {
		o := e.pending[id]
		o.cancelled = true
		o.abort()
		return "cancelled", nil
	}
	fast := e.pending[id].meta.ResumeKey != ""
	if fast && !validDigest(final) || !fast && final != "" {
		return "failed", nil
	}
	if s.commit {
		if s.final != final {
			return "failed", nil
		}
		return "verifying", s.ctx.Done()
	}
	if s.closed || s.active != 0 || s.ev.Done != s.ev.Total {
		return "failed", nil
	}
	if fast {
		s.final = final
		s.targets[0].hash = final
	}
	s.commit = true
	s.wake()
	return "verifying", s.ctx.Done()
}

type idleReader struct {
	r       io.Reader
	c       net.Conn
	refresh time.Time
}

func (i *idleReader) Read(b []byte) (int, error) {
	if now := time.Now(); !now.Before(i.refresh) {
		i.c.SetDeadline(now.Add(25 * time.Second))
		i.refresh = now.Add(time.Second)
	}
	return i.r.Read(b)
}

func (e *Engine) receiveChunk(peer, path string, r io.Reader, n int64, c net.Conn, bound **reception) string {
	args := strings.Split(path, "/")
	var coding string
	if len(args) == 5 {
		coding = args[4]
		if coding != "zero" && coding != "deflate" {
			return "invalid"
		}
		args = args[:4]
	}
	if len(args) != 4 || len(args[3]) != 64 {
		return "invalid"
	}
	idx, err := strconv.Atoi(args[1])
	if err != nil || idx < 0 {
		return "invalid"
	}
	off, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil || off < 0 {
		return "invalid"
	}
	e.mu.Lock()
	if !e.payloadAllowedLocked(peer, args[0]) {
		e.mu.Unlock()
		return "failed"
	}
	s := e.session(peer, args[0])
	if s == nil || (*bound != nil && s != *bound) || s.closed || s.commit || idx >= len(s.targets) || off < s.base || (off-s.base)%s.unit() != 0 {
		e.mu.Unlock()
		return "failed"
	}
	*bound = s
	t := s.targets[idx]
	k := (off - s.base) / s.unit()
	probe := coding == "" && n == 0 && s.pieces != nil
	wireSize := n
	if probe || coding != "" {
		n = min(s.unit(), t.total-off)
	}
	if coding != "" && (!s.codec || !validEncoding(coding, wireSize, n)) {
		e.mu.Unlock()
		return "invalid"
	}
	if k >= int64(len(t.status)) || n <= 0 || n != min(s.unit(), t.total-off) {
		e.mu.Unlock()
		return "invalid"
	}
	if t.status[k] == 1 || e.receiving >= e.cfg.MaxStreams {
		e.mu.Unlock()
		return "busy"
	}
	duplicate := t.status[k] == 2
	if !duplicate {
		t.status[k] = 1
	}
	basisProbe := probe && !duplicate && len(s.basisHints) > 0 && s.basisHints[k]
	if basisProbe {
		s.basisHints[k] = false
	}
	s.active++
	e.receiving++
	e.mu.Unlock()
	stop := context.AfterFunc(s.ctx, func() { c.Close() })
	defer stop()
	h := sha256.New()
	var dst io.Writer = h
	var f *os.File
	if probe && !basisProbe {
		f, err = os.Open(t.path)
		if err == nil {
			r = io.NewSectionReader(f, off, n)
		}
	} else if !probe && !duplicate {
		f, err = os.OpenFile(t.path, os.O_WRONLY, 0)
		if err == nil {
			dst = io.MultiWriter(h, io.NewOffsetWriter(f, off))
		}
	}
	var written int64
	if err == nil {
		if basisProbe {
			if e.copyBasis(s.ctx, s.basis, t.path, off, n, args[3]) {
				written = n
			} else {
				err = ErrFile
			}
		} else if probe {
			written, err = io.CopyN(dst, r, n)
		} else if coding == "zero" {
			written, err = storeZeroBlock(f, off, n, args[3])
		} else if coding == "deflate" {
			written, err = inflateChunk(dst, &idleReader{r: r, c: c}, wireSize, n)
		} else {
			written, err = copyBlock(dst, &idleReader{r: r, c: c}, n)
		}
		if f != nil {
			if ce := f.Close(); err == nil {
				err = ce
			}
		}
	}
	validHash := basisProbe || coding == "zero" || hex.EncodeToString(h.Sum(nil)) == args[3]
	e.mu.Lock()
	var progress Event
	defer func() {
		if progress.Type == "" {
			e.mu.Unlock()
			return
		}
		s.eventMu.Lock()
		e.mu.Unlock()
		defer s.eventMu.Unlock()
		e.cfg.Event(progress)
	}()
	s.active--
	e.receiving--
	s.last = time.Now()
	s.wake()
	if e.session(peer, args[0]) != s || err != nil || written != n || !validHash || s.ctx.Err() != nil {
		if !duplicate {
			t.status[k] = 0
		}
		if probe && s.ctx.Err() == nil {
			if i := t.ordinal + int(k); !duplicate && s.pieces.has(i) {
				s.pieces.Bits[i/8] &^= 1 << uint(i%8)
				s.pieces.Done -= n
			}
			return "missing"
		}
		return "failed"
	}
	if !duplicate {
		t.status[k] = 2
		if p := s.pieces; p != nil {
			i := t.ordinal + int(k)
			if !p.has(i) {
				p.mark(i)
				p.Done += n
				s.updated += n
			}
		}
		s.ev.Done += n
		if probe {
			s.ev.ReusedBytes += n
		} else {
			s.ev.PayloadBytes += wireSize
		}
		inboxBudget.written.Store(s.part, s.ev.Done)
		if !s.batch {
			for s.prefix < int64(len(t.status)) && t.status[s.prefix] == 2 {
				s.prefix++
			}
		}
		if s.sample.update(&s.ev) {
			progress = s.ev
		}
	}
	return "stored"
}
