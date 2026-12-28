// Package lan adapts a single explicitly selected IPv4 subnet to TailShare.
// Discovery data is untrusted. Verify each fingerprint out of band before pinning.
package lan

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bropines/tailshare"
)

var errAddress = errors.New("select an assigned private IPv4 LAN address")

type Adapter struct {
	subnet    netip.Prefix
	broadcast netip.Addr
}

func localPrefixes() []netip.Prefix {
	var out []netip.Prefix
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagBroadcast == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			if p, err := netip.ParsePrefix(addr.String()); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

func Addresses() []string {
	var result []string
	for _, p := range localPrefixes() {
		if _, err := FromPrefix(p); err == nil {
			result = append(result, p.Addr().String())
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}

func Open(ip string) (*Adapter, error) {
	for _, p := range localPrefixes() {
		if p.Addr().String() == ip {
			return FromPrefix(p)
		}
	}
	return nil, errAddress
}

// FromPrefix accepts a host-supplied interface address with its actual
// netmask (for Android, which may restrict net.Interfaces).
func FromPrefix(p netip.Prefix) (*Adapter, error) {
	ip := p.Addr()
	if !p.IsValid() || !ip.Is4() || !ip.IsPrivate() || p.Bits() > 30 || !p.Masked().Addr().IsPrivate() {
		return nil, errAddress
	}
	raw := ip.As4()
	binary.BigEndian.PutUint32(raw[:], binary.BigEndian.Uint32(raw[:])|(^uint32(0)>>p.Bits()))
	last := netip.AddrFrom4(raw)
	if !last.IsPrivate() || ip == last || ip == p.Masked().Addr() {
		return nil, errAddress
	}
	return &Adapter{subnet: p, broadcast: last}, nil
}

func (a *Adapter) ID() string { return "lan:" + a.subnet.Addr().String() }
func (a *Adapter) valid(ip netip.Addr) bool {
	return ip.Is4() && ip.IsPrivate() && a.subnet.Contains(ip) && ip != a.subnet.Addr() && ip != a.broadcast && ip != a.subnet.Masked().Addr()
}
func (a *Adapter) ValidPeer(id string) bool {
	ip, err := netip.ParseAddr(strings.TrimPrefix(id, "lan:"))
	return err == nil && id == "lan:"+ip.String() && a.valid(ip)
}
func (a *Adapter) Listen() (net.Listener, error) {
	return net.Listen("tcp4", netip.AddrPortFrom(a.subnet.Addr(), tailshare.Port).String())
}
func (a *Adapter) Dial(ctx context.Context, id string) (net.Conn, error) {
	if !a.ValidPeer(id) {
		return nil, errAddress
	}
	d := net.Dialer{Timeout: 8 * time.Second, LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(a.subnet.Addr(), 0))}
	return d.DialContext(ctx, "tcp4", net.JoinHostPort(strings.TrimPrefix(id, "lan:"), strconv.Itoa(tailshare.Port)))
}

// ValidateReuse verifies that the current LAN still permits this peer.
func (a *Adapter) ValidateReuse(ctx context.Context, id string, c net.Conn) error {
	got, err := a.Identify(ctx, c)
	if err != nil || got != id || !a.ValidPeer(id) {
		return errAddress
	}
	return ctx.Err()
}
func (a *Adapter) Identify(ctx context.Context, c net.Conn) (string, error) {
	remote, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil || !a.valid(remote.Addr()) {
		return "", errAddress
	}
	return "lan:" + remote.Addr().String(), ctx.Err()
}
