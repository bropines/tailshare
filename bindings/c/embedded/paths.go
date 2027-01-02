// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/netip"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/transport/routes"
)

type routeConfig struct {
	Peer    string `json:"peer"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Weight  int    `json:"weight"`
	Metered bool   `json:"metered"`
}
type datagrams interface {
	listen(net.Listener, tls.Certificate, map[string]bool) (net.Listener, error)
	dial(context.Context, string, netip.AddrPort, string, func(context.Context, string) (net.Conn, error)) (net.Conn, error)
	close()
}

func (s *instance) setupRoutes(c config, cert tls.Certificate, byIP map[netip.Addr]string) error {
	if c.QUIC {
		// UDP must never escape a userspace overlay via the host's network.
		if c.Network != nil || len(c.Routes) > 0 || newDatagrams == nil {
			return ts.ErrProtocol
		}
		s.udp = newDatagrams(cert)
	}
	if len(c.Routes) > 256 || c.Network != nil && len(c.Routes) > 0 {
		return ts.ErrProtocol
	}
	s.paths = make(map[string]*routes.Selector)
	groups := make(map[string][]routeConfig)
	for _, r := range c.Routes {
		if !validAlias.MatchString(r.Name) || s.peers[r.Peer].Port() == 0 {
			return ts.ErrProtocol
		}
		groups[r.Peer] = append(groups[r.Peer], r)
	}
	for id, rs := range groups {
		// Explicit lists replace the default for outbound dials. No hidden fallback.
		policy := routes.Policy{Networks: map[string]routes.Network{}, AllowMetered: c.AllowMetered, Adaptive: c.Parallel}
		var paths []routes.Path
		for _, r := range rs {
			a, valid := addr(r.Address)
			if !valid || a.Port() == 0 || byIP[a.Addr()] != "" && byIP[a.Addr()] != id {
				return ts.ErrProtocol
			}
			byIP[a.Addr()] = id
			policy.Networks[r.Name] = routes.Network{Available: true, Metered: r.Metered}
			paths = append(paths, routes.Path{Name: r.Name, Weight: r.Weight, Dial: func(ctx context.Context, _ string) (net.Conn, error) { return s.dialNetwork(ctx, a.String()) },
				Validate: func(_ context.Context, _ string, conn net.Conn) error { return sameEndpoint(a, conn) }})
		}
		p, err := routes.NewWithPolicy(id, c.Parallel, policy, paths...)
		if err != nil {
			return err
		}
		s.paths[id] = p
	}
	return nil
}
func sameEndpoint(a netip.AddrPort, c net.Conn) error {
	if !a.IsValid() || a.String() != c.RemoteAddr().String() {
		return ts.ErrUntrusted
	}
	return nil
}
func (s *instance) dial(ctx context.Context, id string) (net.Conn, error) {
	a := s.peers[id]
	if a.Port() == 0 {
		return nil, ts.ErrUntrusted
	}
	if p := s.paths[id]; p != nil {
		return p.Dial(ctx, id)
	}
	if s.udp != nil {
		return s.udp.dial(ctx, id, a, s.pins[id], func(ctx context.Context, _ string) (net.Conn, error) { return s.dialNetwork(ctx, a.String()) })
	}
	return s.dialNetwork(ctx, a.String())
}
func (s *instance) reuse(ctx context.Context, id string, c net.Conn) error {
	if s.network != nil {
		if owner, err := s.network.identify(ctx, c); err != nil || owner != id {
			return ts.ErrUntrusted
		}
	}
	if p := s.paths[id]; p != nil {
		return p.ValidateReuse(ctx, id, c)
	}
	return sameEndpoint(s.peers[id], c)
}

var newDatagrams func(tls.Certificate) datagrams
