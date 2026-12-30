package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/bropines/tailshare"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
)

type localAPI interface {
	Status(context.Context) (*ipnstate.Status, error)
	WhoIsProto(context.Context, string, string) (*apitype.WhoIsResponse, error)
}

type network struct {
	api     localAPI
	profile string
	selfIP  netip.Addr
}

// A profile change or address reassignment requires restarting this process.
// Never silently apply pins from a previous login to a new one.
func current(s *ipnstate.Status) (string, netip.Addr, error) {
	if s == nil || s.BackendState != "Running" || s.Self == nil || s.Self.ID == "" || s.Self.Expired || s.CurrentTailnet == nil {
		return "", netip.Addr{}, errors.New("Tailscale is not connected")
	}
	tn := s.CurrentTailnet
	if tn.StableID == "" && tn.MagicDNSSuffix == "" && tn.Name == "" {
		return "", netip.Addr{}, errors.New("unknown tailnet")
	}
	identity := fmt.Sprintf("%q %q %q %q %d", tn.StableID, tn.MagicDNSSuffix, tn.Name, s.Self.ID, s.Self.UserID)
	ip, err := primaryIP(s.Self)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity))), ip, err
}

func primaryIP(p *ipnstate.PeerStatus) (netip.Addr, error) {
	var selected netip.Addr
	for _, a := range p.TailscaleIPs {
		if !a.IsValid() || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
			continue
		}
		if a.Is4() {
			return a, nil
		}
		if !selected.IsValid() {
			selected = a
		}
	}
	if !selected.IsValid() {
		return netip.Addr{}, errors.New("no usable Tailscale address")
	}
	return selected, nil
}

func (n network) status(ctx context.Context) (*ipnstate.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	s, err := n.api.Status(ctx)
	if err != nil {
		return nil, err
	}
	p, a, err := current(s)
	if err != nil {
		return nil, err
	}
	if n.profile != p || n.selfIP != a {
		return nil, errors.New("Tailscale profile or address changed, restart TailShare")
	}
	return s, nil
}

func peer(s *ipnstate.Status, id string) (*ipnstate.PeerStatus, error) {
	for _, p := range s.Peer {
		if p != nil && id != "" && string(p.ID) == id && !p.Expired && p.ID != s.Self.ID {
			return p, nil
		}
	}
	return nil, errors.New("unknown or expired Tailscale peer")
}

func (n network) validateReuse(ctx context.Context, id string, c net.Conn) error {
	s, err := n.status(ctx)
	if err != nil {
		return err
	}
	p, err := peer(s, id)
	if err != nil {
		return err
	}
	ip, err := primaryIP(p)
	if err != nil {
		return err
	}
	remote, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil || remote.Addr().Unmap() != ip.Unmap() {
		return errors.New("Tailscale peer address changed")
	}
	return ctx.Err()
}
func (n network) dial(ctx context.Context, id string) (net.Conn, error) {
	s, err := n.status(ctx)
	if err != nil {
		return nil, err
	}
	p, err := peer(s, id)
	if err != nil {
		return nil, err
	}
	ip, err := primaryIP(p)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 8 * time.Second, LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(n.selfIP, 0))}
	return d.DialContext(ctx, "tcp", netip.AddrPortFrom(ip, tailshare.Port).String())
}

func (n network) identify(ctx context.Context, c net.Conn) (string, error) {
	remote, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	proto := "tcp"
	if c.RemoteAddr().Network() == "udp" {
		proto = "udp"
	}
	w, err := n.api.WhoIsProto(ctx, proto, remote.String())
	if err != nil {
		return "", err
	}
	if w == nil || w.Node == nil || w.Node.Expired || w.Node.UnsignedPeerAPIOnly {
		return "", errors.New("unverified Tailscale peer")
	}
	s, err := n.status(ctx)
	if err != nil {
		return "", err
	}
	p, err := peer(s, string(w.Node.StableID))
	if err != nil || !slices.Contains(p.TailscaleIPs, remote.Addr()) {
		return "", errors.New("Tailscale peer address mismatch")
	}
	return string(p.ID), nil
}
