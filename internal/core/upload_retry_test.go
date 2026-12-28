package core

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// Script only the reply. The upload still uses the normal mTLS handshake,
// request body writer, response parser, slot limiter and retry loop.
func scriptedBlockPeer(t *testing.T, firstBusy bool) (*Engine, *chunkPool, func() int) {
	t.Helper()
	a, b := pair(t, 0, -1)
	dials := 0
	a.cfg.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
		dials++
		state := "stored"
		if firstBusy && dials == 1 {
			state = "busy"
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			c, err := b.secure(ctx, server, "peer", true)
			if err != nil {
				return
			}
			req, err := http.ReadRequest(bufio.NewReader(c))
			if err != nil {
				return
			}
			if _, err = io.Copy(io.Discard, req.Body); err != nil {
				return
			}
			req.Body.Close()
			reply := fmt.Sprintf(`{"protocol":1,"state":%q}`, state)
			fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(reply), reply)
		}()
		return client, nil
	}
	p := &chunkPool{peer: "peer", id: "transfer"}
	t.Cleanup(p.close)
	return a.Engine, p, func() int { return dials }
}

func runSingleBlock(t *testing.T, a *Engine, p *chunkPool) (int, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, chunkPoolKey{}, p)
	failures := 0
	_, err := a.uploadBlock(ctx, p.peer, p.id, block{n: 1}, source{inline: "a", inlineHash: digest([]byte("a"))}, func() { failures++ })
	return failures, err
}

func TestUploadBusyDoesNotCutWindow(t *testing.T) {
	a, p, dials := scriptedBlockPeer(t, true)
	failures, err := runSingleBlock(t, a, p)
	if err != nil || failures != 0 || dials() != 2 {
		t.Fatalf("busy followed by stored: failures=%d dials=%d err=%v", failures, dials(), err)
	}
}

func TestUploadStaleDialsFreshImmediately(t *testing.T) {
	a, p, dials := scriptedBlockPeer(t, false)
	// Simulate two peers closing idle sockets. Only one should be taken.
	for i := 0; i < 2; i++ {
		c, other := net.Pipe()
		other.Close()
		p.put(&channelConn{raw: c, born: time.Now()})
	}
	dial := a.cfg.Dial
	var elapsed time.Duration
	start := time.Now()
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		elapsed = time.Since(start) // Exclude the TLS handshake and response.
		return dial(ctx, id)
	}
	failures, err := runSingleBlock(t, a, p)
	if err != nil || failures != 0 || dials() != 1 || len(p.idle) != 1 || elapsed >= 250*time.Millisecond {
		t.Fatalf("stale: failures=%d dials=%d idle=%d elapsed=%v err=%v", failures, dials(), len(p.idle), elapsed, err)
	}
}

func TestUploadStaleThenFreshFailureCutsWindow(t *testing.T) {
	a, p, dials := scriptedBlockPeer(t, false)
	c, other := net.Pipe()
	other.Close()
	p.put(&channelConn{raw: c, born: time.Now()})
	dial := a.cfg.Dial
	var first time.Time
	var backoff time.Duration
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		if first.IsZero() {
			first = time.Now()
			return nil, io.EOF
		}
		backoff = time.Since(first)
		return dial(ctx, id)
	}
	failures, err := runSingleBlock(t, a, p)
	if err != nil || failures != 1 || dials() != 1 || backoff < 250*time.Millisecond {
		t.Fatalf("fresh failure: failures=%d successful dials=%d backoff=%v err=%v", failures, dials(), backoff, err)
	}
}
