package core

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"time"
)

const syncPath = "/v7/sync"
const syncUpgrade = "tailshare-sync1"

func ValidSyncName(part string) bool { return safeName(part) }

// SetSyncHandler is internal to the trusted daemon. The handler must verify
// plan, peer, pin, ACL and consent before revealing names or file bytes.
func SetSyncHandler(e *Engine, fn func(context.Context, string, string, net.Conn) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return ErrClosed
	}
	if fn == nil || e.cfg.Authorize == nil {
		return ErrRejected
	}
	if e.syncHandler != nil {
		return ErrBusy
	}
	e.syncHandler = fn
	return nil
}
func (e *Engine) serveSync(c net.Conn, peer, pin string) {
	e.mu.Lock()
	fn := e.syncHandler
	if fn == nil || e.ctx.Err() != nil || e.syncIncoming >= 4 {
		e.mu.Unlock()
		return
	}
	e.syncIncoming++
	e.finalizers.Add(1)
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.syncIncoming--; e.mu.Unlock(); e.finalizers.Done() }()
	if pin != e.cfg.Pin(peer) {
		return
	}
	c.SetDeadline(time.Now().Add(ioTimeout))
	if _, err := io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+syncUpgrade+"\r\nTailShare-Sync-Partial: 2\r\n\r\n"); err != nil {
		return
	}
	_ = fn(e.ctx, peer, pin, c)
}

type syncConn struct {
	net.Conn
	r       *bufio.Reader
	partial bool
}

func (c *syncConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// OpenSync transfers ownership of a mutually authenticated connection.
// Caller must close it on cancellation and check permissions for each action.
func OpenSync(ctx context.Context, e *Engine, peer, pin string) (net.Conn, error) {
	if e.cfg.Authorize == nil || peer == "" || !validDigest(pin) || e.targetPin(ctx, peer) != pin {
		return nil, ErrRejected
	}
	if e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	dial, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	raw, err := e.cfg.Dial(dial, peer)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			raw.Close()
		}
	}()
	stop := context.AfterFunc(dial, func() { raw.Close() })
	defer stop()
	raw.SetDeadline(time.Now().Add(ioTimeout))
	c, err := e.secure(dial, raw, peer, false)
	if err != nil {
		return nil, err
	}
	if digest(c.ConnectionState().PeerCertificates[0].Raw) != pin || e.cfg.Pin(peer) != pin {
		return nil, ErrUntrusted
	}
	if e.cfg.OnRoute != nil {
		e.cfg.OnRoute(peer, raw, true)
	}
	if _, err = io.WriteString(c, "POST "+syncPath+" HTTP/1.1\r\nHost: tailshare\r\nConnection: Upgrade\r\nUpgrade: "+syncUpgrade+"\r\nContent-Length: 0\r\n\r\n"); err != nil {
		return nil, err
	}
	lim := &io.LimitedReader{R: c, N: 8192}
	br := bufio.NewReader(lim)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 101 || res.Header.Get("Upgrade") != syncUpgrade {
		return nil, ErrProtocol
	}
	if !stop() || e.ctx.Err() != nil || e.cfg.Pin(peer) != pin {
		return nil, ErrClosed
	}
	lim.N = 1 << 62
	ok = true
	return &syncConn{c, br, res.Header.Get("TailShare-Sync-Partial") == "2"}, nil
}

func SyncUpload(ctx context.Context, e *Engine, source io.Reader) (io.Reader, func(), error) {
	release, err := e.uploads.acquire(ctx, e.cfg.MaxStreams, false)
	if err != nil {
		return nil, nil, err
	}
	if b := e.cfg.Resources; b != nil {
		if err = b.acquireUpload(ctx, e.ctx, false); err != nil {
			release()
			return nil, nil, err
		}
		return paced{ctx: ctx, engine: e, input: source}, func() { b.releaseUpload(); release() }, nil
	}
	return paced{ctx: ctx, engine: e, input: source}, release, nil
}

// SyncPartialCapable reports support advertised in the authenticated
// response. An old responder must never see a new manifest field.
func SyncPartialCapable(c net.Conn) bool {
	conn, ok := c.(*syncConn)
	return ok && conn.partial
}
