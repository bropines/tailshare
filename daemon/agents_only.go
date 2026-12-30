package daemon

import (
	"context"
	"crypto/tls"
	"net"

	ts "github.com/bropines/tailshare"
)

// ListenAgent serves one session-scoped grant alongside an existing engine.
// Use a private transport/local listener, a fresh local server identity and a
// separate freshly provisioned client pin. Cancelling ctx revokes access and
// closes all connections. There is no controller or observer protocol here.
func ListenAgent(ctx context.Context, l net.Listener, server tls.Certificate, clientPin string, handler func(context.Context, string, net.Conn) error) error {
	auth, err := makeAuthority(&Access{Certificate: server, Clients: map[string]Role{clientPin: Agent}, ServeAgent: handler}, nil)
	if err != nil {
		if l != nil {
			l.Close()
		}
		return err
	}
	return listenLocal(ctx, ctx, l, true, func(parent context.Context, c net.Conn) error {
		defer c.Close()
		if !localAddress(c.LocalAddr()) || !localAddress(c.RemoteAddr()) {
			return ts.ErrRejected
		}
		session, cancel := context.WithCancel(parent)
		defer cancel()
		stop := context.AfterFunc(session, func() { c.Close() })
		defer stop()
		secure, role, release, err := auth.accept(session, c, cancel)
		if err != nil {
			return err
		}
		defer release()
		if role != Agent || session.Err() != nil {
			return ts.ErrRejected
		}
		return handler(session, secure.pin, secure)
	})
}
