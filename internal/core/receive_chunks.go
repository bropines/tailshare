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
	sparse, codec bool
	pieces        *pieceMap
	available     []byte
	updated       int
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
func (e *Engine) startReception(o *offer) {
	ctx, cancel := context.WithCancel(e.ctx)
	s := &reception{codec: o.meta.codec, reuse: o.meta.Reuse, ctx: ctx, ready: make(chan struct{}), batch: o.meta.Kind == "batch", signal: make(chan struct{}, 1), ev: o.event("progress")}
	o.session = s
	o.abort = cancel
	go e.runReception(o, s, checkpoint)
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
	if _, busy := writing.LoadOrStore(s.part, true); busy {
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
	allowed := success && e.admits(o)
	e.mu.Lock()
	defer e.mu.Unlock()
	if s.pieces != nil && (o.discard || (!success && s.commit && s.ctx.Err() == nil)) {
		e.mu.Unlock()
		_, _ = removePieces(s.part)
		e.mu.Lock()
	}
	if o.discard && !s.batch && s.pieces == nil {
		_, _ = removePartial(s.part)
	}
	if e.pending[id] != o {
		return
	}
	delete(e.pending, id)
	dst := filepath.Join(e.cfg.ReceiveDir, o.localID+".bin")
	state := "failed"
	ev := o.event(state)
	if o.cancelled {
		ev.Type = "cancelled"
	} else if allowed && s.ctx.Err() == nil && o.pin == e.cfg.Pin(o.peer) && os.Rename(s.part, dst) == nil {
		if s.pieces != nil {
			_ = os.Remove(s.part + ".map")
		}
		ev.Type = "received"
		ev.Path = dst
		ev.Done = ev.Total
		state = "delivered"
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
	e.cfg.Event(ev)
}

// The reception owner is the only journal writer. Chunk workers can
// advance the verified prefix during I/O, coalescing any missed boundaries.
// The same owner finalizes .part only after this loop returns.
func (e *Engine) waitForChunks(s *reception, save func(string, int64) error) {
	timer := time.NewTimer(3 * time.Minute)
	defer timer.Stop()
	var checkpointed int64
	for {
		e.mu.Lock()
		stopped := s.ctx.Err() != nil
		if s.pieces != nil && !stopped && s.updated >= 16 {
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
	for _, t := range s.targets {
		if t.hash == "" {
			if !s.batch {
				return false
			}
			continue
		}
		f, err := os.OpenFile(t.path, os.O_RDWR, 0)
		if err != nil {
			return false
		}
		sum, err := e.fileHash(s.ctx, f)
		synced := f.Sync()
		closed := f.Close()
		if e.cfg.MarkFile != nil && e.cfg.MarkFile(t.path) != nil {
			return false
		}
		if err != nil || sum != t.hash || synced != nil || closed != nil {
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
func (e *Engine) endSession(peer, id string, cancel bool) string {
	var final string
	if !cancel {
		if key, sum, ok := strings.Cut(id, "/"); ok {
			if !validDigest(sum) {
				return "failed"
			}
			id, final = key, sum
		}
	}
	state, done := e.requestCommit(peer, id, cancel, final)
	if done == nil {
		return state
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		e.mu.Lock()
		defer e.mu.Unlock()
		if r, ok := e.completed[id]; ok && r.peer == peer && r.pin == e.cfg.Pin(peer) && r.final == final && r.until.After(time.Now()) {
			return r.state
		}
		return "failed"
	case <-timer.C:
		return "verifying"
	}
}
func (e *Engine) requestCommit(peer, id string, cancel bool, final string) (string, <-chan struct{}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.session(peer, id)
	if s == nil {
		if r, ok := e.completed[id]; ok && r.peer == peer && r.pin == e.cfg.Pin(peer) && r.final == final && time.Now().Before(r.until) {
			return r.state, nil
		}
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
	r io.Reader
	c net.Conn
}

func (i idleReader) Read(b []byte) (int, error) {
	i.c.SetDeadline(time.Now().Add(25 * time.Second))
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
	if s == nil || (*bound != nil && s != *bound) || s.closed || s.commit || idx >= len(s.targets) || off < s.base || (off-s.base)%chunkSize != 0 {
		e.mu.Unlock()
		return "failed"
	}
	*bound = s
	t := s.targets[idx]
	k := (off - s.base) / chunkSize
	probe := coding == "" && n == 0 && s.pieces != nil
	wireSize := n
	if probe || coding != "" {
		n = min(chunkSize, t.total-off)
	}
	if coding != "" && (!s.codec || !validEncoding(coding, wireSize, n)) {
		e.mu.Unlock()
		return "invalid"
	}
	if k >= int64(len(t.status)) || n <= 0 || n != min(chunkSize, t.total-off) {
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
	s.active++
	e.receiving++
	e.mu.Unlock()
	stop := context.AfterFunc(s.ctx, func() { c.Close() })
	defer stop()
	h := sha256.New()
	var dst io.Writer = h
	var f *os.File
	if probe {
		f, err = os.Open(t.path)
		if err == nil {
			r = io.NewSectionReader(f, off, n)
		}
	} else if !duplicate {
		f, err = os.OpenFile(t.path, os.O_WRONLY, 0)
		if err == nil {
			dst = io.MultiWriter(h, io.NewOffsetWriter(f, off))
		}
	}
	var written int64
	if err == nil {
		if probe {
			written, err = io.CopyN(dst, r, n)
		} else if coding == "zero" {
			// Different workers own disjoint ranges. Never truncate another
			// worker's later write or skip stale bytes in a resumed file.
			if f != nil {
				if st, statErr := f.Stat(); statErr == nil && st.Size() <= off {
					_, err = f.WriteAt([]byte{0}, off+n-1)
					dst = h
				}
			}
			if err == nil {
				written, err = copyBlock(dst, zeroReader{}, n)
			}
		} else if coding == "deflate" {
			written, err = inflateChunk(dst, idleReader{r, c}, wireSize, n)
		} else {
			written, err = copyBlock(dst, idleReader{r, c}, n)
		}
		if f != nil {
			if ce := f.Close(); err == nil {
				err = ce
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s.active--
	e.receiving--
	s.last = time.Now()
	s.wake()
	if e.session(peer, args[0]) != s || err != nil || written != n || hex.EncodeToString(h.Sum(nil)) != args[3] || s.ctx.Err() != nil {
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
				s.updated++
			}
		}
		s.ev.Done += n
		if probe {
			s.ev.ReusedBytes += n
		} else {
			s.ev.PayloadBytes += wireSize
		}
		inboxBudget.Lock()
		inboxBudget.written[s.part] = s.ev.Done
		inboxBudget.Unlock()
		if !s.batch {
			for s.prefix < int64(len(t.status)) && t.status[s.prefix] == 2 {
				s.prefix++
			}
		}
		if s.sample.update(&s.ev) {
			e.cfg.Event(s.ev)
		}
	}
	return "stored"
}
