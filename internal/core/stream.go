package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"hash"
	"io"
	"net"
	"strings"
	"time"
)

const streamsPath = "/v2/streams/"

// A stream is deliberately distinct from a normal file. The consumer sees
// authenticated TLS bytes before the final digest can be checked.
func validStream(m message, limit int64) bool {
	if m.Total <= 0 || m.Size != 0 || m.Chunks || m.Reuse || m.SHA256 != "" || !safeName(m.Name) {
		return false
	}
	if !strings.HasPrefix(m.MIME, "audio/") && !strings.HasPrefix(m.MIME, "video/") && m.MIME != "application/octet-stream" {
		return false
	}
	m.SHA256 = strings.Repeat("0", 64)
	m.Kind = "file"
	return validFile(m, limit)
}

type streamDigest struct {
	h      hash.Hash
	source *io.LimitedReader
	tail   *bytes.Reader
}

func (d *streamDigest) Read(p []byte) (int, error) {
	if d.source.N != 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if d.tail == nil {
		d.tail = bytes.NewReader(d.h.Sum(nil))
	}
	return d.tail.Read(p)
}

// A long stream has no chunk boundaries at which to revalidate trust.
// Sample the pin along with progress, including after a blocking Read.
type streamReader struct {
	ctx   context.Context
	e     *Engine
	src   io.Reader
	pin   string
	ev    Event
	speed speedSample
}

func (s *streamReader) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if s.speed.start.IsZero() {
		s.speed.start = time.Now()
	}
	n, err := s.src.Read(b)
	if e := s.ctx.Err(); e != nil {
		return 0, e
	}
	s.ev.Done += int64(n)
	if n > 0 && s.speed.update(&s.ev) {
		if !s.e.allowed(AccessRequest{PeerID: s.ev.PeerID, Pin: s.pin, Kind: "stream", Name: s.ev.Name, MIME: s.ev.MIME, Size: s.ev.Total, Outgoing: s.ev.Outgoing}) {
			return 0, ErrRejected
		}
		if s.e.cfg.Pin(s.ev.PeerID) != s.pin {
			return 0, ErrUntrusted
		}
		s.e.mu.Lock()
		if s.ctx.Err() == nil && s.e.ctx.Err() == nil {
			s.e.cfg.Event(s.ev)
		}
		s.e.mu.Unlock()
	}
	return n, err
}

// SendStream sends exactly size bytes in one pass, without staging or
// automatic retry. The caller must unblock src on cancellation.
func (e *Engine) SendStream(ctx context.Context, peer, name, media string, size int64, src io.Reader) error {
	ctx, cancel := context.WithCancel(e.bind(ctx, peer))
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	id, err := newID()
	if err != nil {
		return err
	}
	m := message{ID: id, Kind: "stream", Total: size, Name: name, MIME: media}
	if src == nil || !validStream(m, e.cfg.MaxFileSize) {
		return ErrFile
	}
	ctx = e.withUpload(ctx, peer, m)
	// Even older receivers start a 20 s PUT deadline at consent. Queue
	// before making the offer, without holding a file upload slot.
	release, err := e.streamUploads.acquire(ctx, e.cfg.MaxStreams, false)
	if err != nil {
		return err
	}
	defer release()
	if err = e.exchange(ctx, peer, "POST", offers, &m, "accepted"); err != nil {
		return err
	}
	if m.Offset != 0 || m.Chunks {
		return ErrProtocol
	}
	h := sha256.New()
	limited := &io.LimitedReader{R: src, N: size}
	ev := Event{Type: "progress", Outgoing: true, Kind: "stream", PeerID: peer, ID: id, Name: name, MIME: media, Total: size}
	ev.Tag, _ = ctx.Value(tagKey{}).(string)
	data := io.TeeReader(&streamReader{ctx: ctx, e: e, src: limited, pin: ctx.Value(expectedPin{}).(string), ev: ev}, h)
	body := io.MultiReader(data, &streamDigest{h: h, source: limited})
	err = e.exchange(ctx, peer, "PUT", streamsPath+id, &message{Total: size + sha256.Size, payload: paced{ctx, e, body, nil}}, "delivered")
	if limited.N != 0 && err == nil {
		return ErrFile
	}
	return err
}

func (e *Engine) receiveStream(peer, id string, r io.Reader, n int64, c net.Conn) error {
	e.mu.Lock()
	if !e.payloadAllowedLocked(peer, id) {
		e.mu.Unlock()
		return ErrRejected
	}
	o := e.pending[id]
	if o == nil || o.meta.Kind != "stream" || !o.accepted || o.peer != peer || o.pin != e.cfg.Pin(peer) || e.cfg.ConsumeStream == nil || o.abort != nil || e.ctx.Err() != nil || n != o.meta.Total+sha256.Size || !o.timer.Stop() {
		e.mu.Unlock()
		return ErrOffer
	}
	ctx, stop := context.WithCancel(e.ctx)
	o.abort = stop
	interrupt := context.AfterFunc(ctx, func() { c.Close() })
	e.mu.Unlock()
	defer stop()
	defer interrupt()
	h := sha256.New()
	raw := &idleReader{r: r, c: c}
	data := &io.LimitedReader{R: io.TeeReader(&streamReader{ctx: ctx, e: e, src: raw, pin: o.pin, ev: o.event("progress")}, h), N: o.meta.Total}
	err := e.cfg.ConsumeStream(ctx, o.event("stream"), data)
	if err == nil && data.N == 0 {
		var digest [sha256.Size]byte
		if _, err = io.ReadFull(raw, digest[:]); err == nil && !bytes.Equal(h.Sum(nil), digest[:]) {
			err = ErrFile
		}
	} else {
		err = ErrFile
	}
	allowed := e.admits(o)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pending[id] != o {
		return ErrClosed
	}
	delete(e.pending, id)
	if !allowed || ctx.Err() != nil || o.cancelled || o.pin != e.cfg.Pin(peer) {
		e.cfg.Event(o.event("cancelled"))
		return ErrClosed
	}
	if err != nil {
		e.cfg.Event(o.event("failed"))
		return err
	}
	ev := o.event("received")
	ev.Done = ev.Total
	e.cfg.Event(ev)
	return nil
}
