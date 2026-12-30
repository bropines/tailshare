//go:build !noquic

package main

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/bropines/tailshare"
	tq "github.com/bropines/tailshare/transport/quic"
)

const quicAvailable = true

func enableQUIC(n network, cfg *tailshare.Config) *tq.Pool {
	pool := tq.NewPool(cfg.Certificate)
	tcp := cfg.Dial
	cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		status, err := n.status(ctx)
		if err != nil {
			return nil, err
		}
		p, err := peer(status, id)
		if err != nil {
			return nil, err
		}
		ip, err := primaryIP(p)
		if err != nil {
			return nil, err
		}
		return pool.Dial(ctx, id, netip.AddrPortFrom(ip, tailshare.Port), cfg.Pin(id), tcp)
	}
	return pool
}
func listenQUIC(l net.Listener, cfg tailshare.Config, id string) (net.Listener, error) {
	return tq.Listen(l.Addr().String(), cfg.Certificate, func(pin string) bool { return pin != "" && cfg.Pin(id) == pin }, l)
}

func drainQUIC(parent context.Context, l net.Listener) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	_ = tq.Drain(ctx, l)
}

func listenPinnedQUIC(l net.Listener, cfg tailshare.Config, pins *pinStore) (net.Listener, error) {
	return tq.Listen(l.Addr().String(), cfg.Certificate, func(fp string) bool {
		if !validPin(fp) {
			return false
		}
		pins.mu.RLock()
		defer pins.mu.RUnlock()
		for _, known := range pins.pins {
			if known == fp {
				return true
			}
		}
		return false
	}, l)
}
