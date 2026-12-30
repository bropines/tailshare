// Package local opens same-user IPC streams. Always authenticate the
// application with mutual TLS before sending any commands or credentials.
// This transport has no network fallback.
package local

import (
	"context"
	"net"
	"os"
)

// NewListener opens a private local endpoint. On Linux and macOS path is
// an absolute socket path in a pre-existing, owned 0700 directory. On
// Windows it is a profile token of 1–64 ASCII letters, digits, '_' or '-'.
func NewListener(path string) (net.Listener, error) {
	l, err := listen(path)
	if err != nil {
		return nil, err
	}
	return checkedListener{l}, nil
}

type checkedListener struct{ net.Listener }

func (l checkedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if peerAllowed(c, false) {
			return c, nil
		}
		c.Close()
	}
}

// Dial connects to a local endpoint and verifies the server's OS identity.
// Set a context deadline to bound waits on a busy server.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := dial(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		c.Close()
		return nil, err
	}
	if !peerAllowed(c, true) {
		c.Close()
		return nil, os.ErrPermission
	}
	return c, nil
}
