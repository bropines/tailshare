package core

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The pool belongs to one sendChunks invocation, never to the address book.
// Each connection has at most one outstanding PUT. Other requests still dial.
const (
	maxPuts       = 128
	reuseLifetime = time.Minute
	reuseIdle     = 6 * time.Second
)

type chunkPoolKey struct{}
type chunkPool struct {
	peer, id string
	mu       sync.Mutex
	idle     []*channelConn
	closed   bool
}
type channelConn struct {
	raw        net.Conn
	tls        *tls.Conn
	born, used time.Time
}

// Timeouts can indicate congestion even on a reused connection.
func staleSocket(err error) bool {
	if err == nil {
		return false
	}
	var op *net.OpError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) ||
		(errors.As(err, &op) && !op.Timeout())
}

func (p *chunkPool) take() *channelConn {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.idle) > 0 {
		i := len(p.idle) - 1
		c := p.idle[i]
		p.idle[i] = nil
		p.idle = p.idle[:i]
		if time.Since(c.used) < reuseIdle/2 && time.Since(c.born) < reuseLifetime {
			return c
		}
		c.raw.Close()
	}
	return nil
}
func (p *chunkPool) put(c *channelConn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.idle) >= StreamLimit {
		c.raw.Close()
		return
	}
	c.used = time.Now()
	p.idle = append(p.idle, c)
}
func (p *chunkPool) trim(limit int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.idle) > limit {
		last := len(p.idle) - 1
		p.idle[last].raw.Close()
		p.idle[last] = nil
		p.idle = p.idle[:last]
	}
}
func (p *chunkPool) close() {
	p.mu.Lock()
	p.closed = true
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, c := range idle {
		c.raw.Close()
	}
}
func (e *Engine) stillTrusted(c *tls.Conn, peer string) bool {
	cert := c.ConnectionState().PeerCertificates[0]
	now := time.Now()
	return !now.Before(cert.NotBefore) && !now.After(cert.NotAfter) && digest(cert.Raw) == e.cfg.Pin(peer)
}

// Only PUTs for the same live reception may follow. Never pipeline requests,
// or drain a rejected body to keep the socket alive.
func (e *Engine) serveBlocks(c net.Conn, conn *tls.Conn, peer string, lim *io.LimitedReader, br *bufio.Reader, req *http.Request) {
	born := time.Now()
	var bound *reception
	var id string
	for n := 1; ; n++ {
		if req.Method != "PUT" || req.Host != "tailshare" || req.URL.RawQuery != "" || len(req.TransferEncoding) > 0 || !strings.HasPrefix(req.RequestURI, chunks) || req.ContentLength < 0 || req.ContentLength > chunkSize || int64(br.Buffered()) > req.ContentLength || !e.stillTrusted(conn, peer) {
			return
		}
		path := strings.TrimPrefix(req.RequestURI, chunks)
		next, _, ok := strings.Cut(path, "/")
		if !ok || (n > 1 && next != id) {
			return
		}
		id = next
		lim.N = req.ContentLength - int64(br.Buffered())
		state := e.receiveChunk(peer, path, req.Body, req.ContentLength, c, &bound)
		keep := state == "stored" && bound != nil && bound.reuse && !req.Close && req.ProtoMajor == 1 && req.ProtoMinor == 1 && n < maxPuts && time.Since(born) < reuseLifetime && lim.N == 0 && br.Buffered() == 0 && e.stillTrusted(conn, peer)
		if state == "stored" {
			if err := req.Body.Close(); err != nil {
				return
			}
		}
		mode := "close"
		if keep {
			mode = "keep-alive"
		}
		data := fmt.Sprintf(`{"protocol":1,"state":%q}`, state)
		var feedback string
		if state == "stored" {
			feedback = e.cfg.feedbackReply(req.Header)
		}
		if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: %s\r\n%sContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", mode, feedback, len(data), data); err != nil || !keep {
			return
		}
		if err := c.SetDeadline(time.Now().Add(reuseIdle)); err != nil {
			return
		}
		lim.N = 8192
		var err error
		req, err = http.ReadRequest(br)
		if err != nil {
			return
		}
		// A new LocalAPI lookup also catches a changed host profile.
		ctx, stop := context.WithTimeout(e.ctx, reuseIdle)
		current, err := e.cfg.Identify(ctx, c)
		stop()
		if err != nil || current != peer {
			return
		}
	}
}
