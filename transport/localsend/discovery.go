package localsend

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"strings"
	"time"
)

// Discover actively announces the alias, TLS fingerprint and service port
// on the selected interface and reports untrusted LAN hints to Found.
// It never connects to an advertised address. Verify the pin independently
// before granting permissions. Run Serve separately to handle HTTPS replies.
func (a *Adapter) Discover(ctx context.Context, iface *net.Interface) error {
	if iface == nil || a.cfg.Found == nil || ctx.Err() != nil {
		return ErrInvalid
	}
	addresses, err := iface.Addrs()
	if err != nil {
		return err
	}
	match := false
	for _, addr := range addresses {
		if p, err := netip.ParsePrefix(addr.String()); err == nil && p == a.cfg.Local {
			match = true
		}
	}
	if !match {
		return ErrInvalid
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 167), Port: int(a.cfg.Port)}
	c, err := net.ListenMulticastUDP("udp4", iface, group)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	announce := func(start bool) error {
		d := a.info
		d.Announce = start
		data, _ := json.Marshal(d)
		_, err := c.WriteToUDP(data, group)
		return err
	}
	if err = announce(true); err != nil {
		return err
	}
	var last time.Time
	var data [2049]byte
	for {
		n, addr, err := c.ReadFromUDPAddrPort(data[:])
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if n >= len(data) {
			continue
		}
		peer, reply, ok := a.hint(addr.Addr(), data[:n])
		if !ok {
			continue
		}
		if reply && time.Since(last) >= time.Second {
			last = time.Now()
			if err = announce(false); err != nil {
				return err
			}
		}
		a.cfg.Found(peer)
	}
}
func (a *Adapter) hint(ip netip.Addr, data []byte) (Peer, bool, bool) {
	var d device
	if !a.inLAN(ip) || !parse(data, &d) || !validDevice(d) || d.Protocol != "https" || d.Port == 0 || !validPin(d.Fingerprint) || strings.EqualFold(d.Fingerprint, a.info.Fingerprint) {
		return Peer{}, false, false
	}
	return Peer{netip.AddrPortFrom(ip, d.Port), strings.ToLower(d.Fingerprint), d.Alias}, d.Announce, true
}
