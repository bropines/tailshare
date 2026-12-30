//go:build noquic

package main

import (
	"context"
	"io"
	"net"

	"github.com/bropines/tailshare"
)

const quicAvailable = false

// parseCLI rejects --quic before these paths can be selected.
func enableQUIC(network, *tailshare.Config) io.Closer                         { return nil }
func listenQUIC(net.Listener, tailshare.Config, string) (net.Listener, error) { return nil, errUsage }
func drainQUIC(context.Context, net.Listener)                                 {}

func listenPinnedQUIC(net.Listener, tailshare.Config, *pinStore) (net.Listener, error) {
	return nil, errUsage
}
