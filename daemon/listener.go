package daemon

import (
	"context"
	"net"
	"sync"

	ts "github.com/bropines/tailshare"
)

// ListenIPC serves a private listener until cancellation or service shutdown.
// Use transport/local to enforce OS-level peer checks. No TCP fallback.
func (s *Service) ListenIPC(parent context.Context, l net.Listener) error {
	return listenLocal(parent, s.ctx, l, s.auth != nil, s.ServeIPC)
}

func listenLocal(parent, lifetime context.Context, l net.Listener, enabled bool, serve func(context.Context, net.Conn) error) error {
	if l == nil {
		return ts.ErrProtocol
	}
	defer l.Close()
	if !enabled || !localAddress(l.Addr()) {
		return ts.ErrRejected
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	context.AfterFunc(ctx, func() { l.Close() })
	// Bound goroutines even when Accept returns faster than TLS starts.
	// An authenticated session must leave room for new handshakes.
	slots := make(chan struct{}, maxHandshakes+maxSessions)
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return parent.Err()
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			wg.Add(1)
			go func() { defer wg.Done(); defer func() { <-slots }(); _ = serve(ctx, c) }()
		default:
			c.Close()
		}
	}
}
func localAddress(addr net.Addr) bool {
	if addr == nil {
		return false
	}
	switch addr.Network() {
	case "unix", "pipe", "named-pipe":
		return true
	}
	return false
}
