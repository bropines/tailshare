//go:build tailshare_quic

// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"crypto/tls"
	"github.com/bropines/tailshare/transport/quic"
	"net"
	"net/netip"
)

type quicBackend struct{ pool *quic.Pool }

func init() { newDatagrams = func(c tls.Certificate) datagrams { return quicBackend{quic.NewPool(c)} } }
func (q quicBackend) listen(l net.Listener, c tls.Certificate, allowed map[string]bool) (net.Listener, error) {
	return quic.Listen(l.Addr().String(), c, func(pin string) bool { return allowed[pin] }, l)
}
func (q quicBackend) dial(ctx context.Context, id string, a netip.AddrPort, pin string, f func(context.Context, string) (net.Conn, error)) (net.Conn, error) {
	return q.pool.Dial(ctx, id, a, pin, f)
}
func (q quicBackend) close() { _ = q.pool.Close() }
