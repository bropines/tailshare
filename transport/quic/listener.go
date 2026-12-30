package quic

import (
	"context"
	"crypto/tls"
	"net"
	"sync"

	q "github.com/quic-go/quic-go"
)

// Listen binds a UDP endpoint and optionally takes ownership of an existing
// TCP listener on success. Addr reports the UDP endpoint. allow must be
// concurrency safe and recognize only explicitly trusted leaf pins.
// Config.Identify and Config.Pin still authorize every incoming SDK stream.
func Listen(addr string, cert tls.Certificate, allow func(string) bool, tcp net.Listener) (net.Listener, error) {
	return ListenWithWindows(addr, cert, allow, tcp, ReceiveWindows{})
}

// ListenWithWindows is like Listen with explicit QUIC receive windows for
// incoming uploads. Invalid windows leave tcp untouched and do not bind UDP.
func ListenWithWindows(addr string, cert tls.Certificate, allow func(string) bool, tcp net.Listener, windows ReceiveWindows) (net.Listener, error) {
	if err := windows.validate(); err != nil {
		return nil, err
	}
	udp, err := q.ListenAddr(addr, security(cert, allow), windows.config(56))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &listener{udp: udp, tcp: tcp, ctx: ctx, cancel: cancel, in: make(chan net.Conn)}
	go l.serveUDP()
	if tcp != nil {
		go l.serveTCP()
	}
	return l, nil
}

type listener struct {
	mu     sync.Mutex
	live   map[*q.Conn]bool
	udp    *q.Listener
	tcp    net.Listener
	ctx    context.Context
	cancel context.CancelFunc
	in     chan net.Conn
	once   sync.Once
	err    error
}

func (l *listener) Addr() net.Addr { return l.udp.Addr() }
func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.in:
		if l.ctx.Err() != nil {
			c.Close()
			return nil, l.err
		}
		return c, nil
	case <-l.ctx.Done():
		return nil, l.err
	}
}
func (l *listener) Close() error { l.stop(net.ErrClosed); return nil }
func (l *listener) stop(err error) {
	l.once.Do(func() {
		l.err = err
		l.cancel()
		l.udp.Close()
		if l.tcp != nil {
			l.tcp.Close()
		}
	})
}
func (l *listener) deliver(c net.Conn, done <-chan struct{}) {
	select {
	case l.in <- c:
		return
	case <-done:
	case <-l.ctx.Done():
	}
	c.Close()
}
func (l *listener) serveTCP() {
	for {
		c, err := l.tcp.Accept()
		if err != nil {
			l.stop(err)
			return
		}
		l.deliver(c, nil)
	}
}
func (l *listener) serveUDP() {
	slots := make(chan struct{}, 64)
	for {
		c, err := l.udp.Accept(l.ctx)
		if err != nil {
			l.stop(err)
			return
		}
		select {
		case slots <- struct{}{}:
			l.mu.Lock()
			if l.live == nil {
				l.live = make(map[*q.Conn]bool)
			}
			l.live[c] = true
			l.mu.Unlock()
			go func() {
				defer func() { l.mu.Lock(); delete(l.live, c); l.mu.Unlock(); <-slots }()
				defer c.CloseWithError(0, "listener stopped")
				for {
					s, err := c.AcceptStream(l.ctx)
					if err != nil {
						return
					}
					l.deliver(wrap(s, c), c.Context().Done())
				}
			}()
		default:
			c.CloseWithError(1, "busy")
		}
	}
}

// Drain waits for currently connected senders to retire their sessions.
// A successful local stream write can still be queued in quic-go. Use only
// with a bounded context after a one-shot transfer, before closing the listener.
func Drain(ctx context.Context, ln net.Listener) error {
	l, ok := ln.(*listener)
	if !ok {
		return nil
	}
	l.mu.Lock()
	var active []<-chan struct{}
	for c := range l.live {
		active = append(active, c.Context().Done())
	}
	l.mu.Unlock()
	for _, done := range active {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
