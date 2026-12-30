// Package quic adapts pinned QUIC sessions to TailShare's stream API.
// Every stream still carries the SDK's own mutual TLS handshake.
package quic

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/bropines/tailshare"
	q "github.com/quic-go/quic-go"
)

func security(cert tls.Certificate, allow func(string) bool) *tls.Config {
	return &tls.Config{
		Certificates:           []tls.Certificate{cert},
		MinVersion:             tls.VersionTLS13,
		NextProtos:             []string{"tailshare-stream/1"},
		SessionTicketsDisabled: true,
		// Self-signed identities: verify the exact leaf pin in both roles.
		InsecureSkipVerify: true,
		ClientAuth:         tls.RequireAnyClientCert,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) > 0 && allow != nil && allow(tailshare.Fingerprint(tls.Certificate{Certificate: [][]byte{s.PeerCertificates[0].Raw}})) {
				return nil
			}
			return tailshare.ErrUntrusted
		},
	}
}

// ReceiveWindows configures local QUIC flow control in bytes. Zero value
// selects quic-go defaults. Otherwise specify all four fields. The initial
// limits must be at least 64 KiB, at most 1 MiB per stream and 4 MiB per
// connection. Growth is capped at 8 MiB per stream and 32 MiB per connection.
// A connection shares its credit across all streams. These limits apply per
// session and do not account for other sessions or SDK payload buffers.
type ReceiveWindows struct {
	InitialStream, MaxStream         uint64
	InitialConnection, MaxConnection uint64
}

func (w ReceiveWindows) validate() error {
	if w == (ReceiveWindows{}) {
		return nil
	}
	if w.InitialStream < 64<<10 || w.InitialStream > 1<<20 || w.InitialStream > w.MaxStream || w.MaxStream > 8<<20 {
		return errors.New("quic: invalid stream receive windows")
	}
	if w.InitialConnection < w.InitialStream || w.InitialConnection > 4<<20 || w.InitialConnection > w.MaxConnection ||
		w.MaxConnection < w.MaxStream || w.MaxConnection > 32<<20 {
		return errors.New("quic: invalid connection receive windows")
	}
	return nil
}

func (w ReceiveWindows) config(incoming int64) *q.Config {
	return &q.Config{
		MaxIdleTimeout:                 time.Minute,
		MaxIncomingStreams:             incoming,
		MaxIncomingUniStreams:          -1,
		InitialStreamReceiveWindow:     w.InitialStream,
		MaxStreamReceiveWindow:         w.MaxStream,
		InitialConnectionReceiveWindow: w.InitialConnection,
		MaxConnectionReceiveWindow:     w.MaxConnection,
	}
}

type stream struct {
	*q.Stream
	session *q.Conn
	once    sync.Once
	writes  sync.Mutex
}

func wrap(s *q.Stream, c *q.Conn) net.Conn { return &stream{Stream: s, session: c} }
func (s *stream) LocalAddr() net.Addr      { return s.session.LocalAddr() }
func (s *stream) RemoteAddr() net.Addr     { return s.session.RemoteAddr() }
func (s *stream) Write(p []byte) (int, error) {
	s.writes.Lock()
	defer s.writes.Unlock()
	return s.Stream.Write(p)
}
func (s *stream) Close() (err error) {
	s.once.Do(func() {
		s.CancelRead(0)
		// quic-go forbids concurrent Write and Close. Interrupt a blocked
		// writer, otherwise finish gracefully to deliver buffered replies.
		if !s.writes.TryLock() {
			s.CancelWrite(0)
			return
		}
		defer s.writes.Unlock()
		err = s.Stream.Close()
	})
	return
}

type route struct {
	peer, pin string
	addr      netip.AddrPort
}
type entry struct {
	ready   chan struct{}
	conn    *q.Conn
	timeout error
}

// Pool belongs to one local identity and profile. Close it on profile changes.
type Pool struct {
	cert     tls.Certificate
	windows  ReceiveWindows
	mu       sync.Mutex
	sessions map[route]*entry
	ctx      context.Context
	cancel   context.CancelFunc
}

// NewPool uses quic-go's default flow control settings.
func NewPool(cert tls.Certificate) *Pool {
	return newPool(cert, ReceiveWindows{})
}

// NewPoolWithWindows controls incoming data on client-initiated streams,
// such as Drive downloads. New sessions inherit a copy of windows.
func NewPoolWithWindows(cert tls.Certificate, windows ReceiveWindows) (*Pool, error) {
	if err := windows.validate(); err != nil {
		return nil, err
	}
	return newPool(cert, windows), nil
}

func newPool(cert tls.Certificate, windows ReceiveWindows) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	return &Pool{cert: cert, windows: windows, sessions: make(map[route]*entry), ctx: ctx, cancel: cancel}
}

func (p *Pool) Close() error {
	p.cancel()
	p.mu.Lock()
	var active []*q.Conn
	for _, e := range p.sessions {
		if e.conn != nil {
			active = append(active, e.conn)
		}
	}
	p.mu.Unlock()
	for _, c := range active {
		c.CloseWithError(0, "")
	}
	return nil
}

// Dial opens a fresh stream. The caller must resolve the approved address
// and current pin on every call. Optional fallback is attempted only for
// handshake timeouts, before exposing a stream, never for pin failures.
func (p *Pool) Dial(ctx context.Context, peer string, addr netip.AddrPort, pin string, fallback func(context.Context, string) (net.Conn, error)) (net.Conn, error) {
	if _, err := hex.DecodeString(pin); err != nil || peer == "" || len(pin) != 64 || strings.ToLower(pin) != pin || !addr.IsValid() || addr.Port() == 0 {
		return nil, tailshare.ErrUntrusted
	}
	c, err := p.get(ctx, route{peer, pin, addr})
	if err != nil {
		if fallback != nil && ctx.Err() == nil && p.ctx.Err() == nil && timedOut(err) {
			return fallback(ctx, peer)
		}
		return nil, err
	}
	s, err := c.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return wrap(s, c), nil
}

func timedOut(err error) bool {
	var timeout *q.HandshakeTimeoutError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout)
}

func (p *Pool) get(ctx context.Context, k route) (*q.Conn, error) {
	for {
		p.mu.Lock()
		if p.ctx.Err() != nil {
			p.mu.Unlock()
			return nil, net.ErrClosed
		}
		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return nil, err
		}
		if e := p.sessions[k]; e != nil {
			if e.timeout != nil {
				p.mu.Unlock()
				return nil, e.timeout
			}
			if e.conn == nil {
				p.mu.Unlock()
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-e.ready:
					continue
				}
			}
			if e.conn.Context().Err() == nil {
				p.mu.Unlock()
				return e.conn, nil
			}
		}
		e := &entry{ready: make(chan struct{})}
		p.sessions[k] = e
		p.mu.Unlock()
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		stop := context.AfterFunc(p.ctx, cancel)
		c, err := q.DialAddr(attempt, k.addr.String(), security(p.cert, func(fp string) bool { return fp == k.pin }), p.windows.config(-1))
		stop()
		cancel()
		p.mu.Lock()
		close(e.ready)
		forget := func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.sessions[k] == e {
				delete(p.sessions, k)
			}
		}
		// Suppress a separate handshake delay on every chunk over blocked UDP.
		if err != nil && timedOut(err) && ctx.Err() == nil && p.ctx.Err() == nil {
			e.timeout = err
			time.AfterFunc(30*time.Second, forget)
			p.mu.Unlock()
			return nil, err
		}
		if err != nil || p.ctx.Err() != nil {
			delete(p.sessions, k)
			p.mu.Unlock()
			if err != nil {
				return nil, err
			}
			c.CloseWithError(0, "")
			return nil, net.ErrClosed
		}
		e.conn = c
		context.AfterFunc(c.Context(), forget)
		p.mu.Unlock()
		return c, nil
	}
}
