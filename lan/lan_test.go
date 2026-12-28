package lan

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
)

func TestSamePrivateSubnet(t *testing.T) {
	for _, prefix := range []string{"127.0.0.1/8", "169.254.1.1/16", "100.64.0.1/10", "172.32.0.1/16", "192.168.1.1/15", "10.0.3.2/31", "10.0.3.2/32", "10.0.0.0/8", "10.0.0.255/24", "fd12::2/64", "0.0.0.0/0", "192.0.2.1/24"} {
		if _, err := FromPrefix(netip.MustParsePrefix(prefix)); err == nil {
			t.Fatal(prefix)
		}
	}
	a, err := FromPrefix(netip.MustParsePrefix("172.16.8.9/23"))
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() != "lan:172.16.8.9" || !a.ValidPeer("lan:172.16.9.200") || a.broadcast.String() != "172.16.9.255" {
		t.Fatal(a)
	}
	for _, id := range []string{"172.16.9.200", "lan:172.16.8.9", "lan:172.16.10.1", "lan:172.16.9.255", "lan:172.16.8.0", "lan:localhost", "lan:172.16.9.1:99", "lan:100.64.0.1", "lan:::ffff:172.16.8.1"} {
		if a.ValidPeer(id) {
			t.Fatal(id)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Discover(ctx); err != context.Canceled {
		t.Fatal(err)
	}
}
func TestUntrustedHints(t *testing.T) {
	a, _ := FromPrefix(netip.MustParsePrefix("192.168.1.5/24"))
	fp := strings.Repeat("aa", 32)
	raw, _ := json.Marshal(announcement{"nonce", "x\n\u202e\x1by", fp})
	src := netip.MustParseAddr("192.168.1.9")
	peer, ok := a.parseAnnouncement(raw, src, "nonce")
	if !ok || peer.Name != "xy" || peer.ID != "lan:192.168.1.9" || peer.Fingerprint != fp {
		t.Fatal(peer)
	}
	for _, ip := range []string{"192.168.1.5", "192.168.1.255", "192.168.2.1", "127.0.0.1"} {
		if _, ok := a.parseAnnouncement(raw, netip.MustParseAddr(ip), "nonce"); ok {
			t.Fatal(ip)
		}
	}
	if _, ok := a.parseAnnouncement(raw, src, "old"); ok {
		t.Fatal("mismatched nonce")
	}
	if _, ok := a.parseAnnouncement(append(raw, make([]byte, packetSize)...), src, "nonce"); ok {
		t.Fatal("oversized reply")
	}
	bad, _ := json.Marshal(announcement{"nonce", "test", "short"})
	if _, ok := a.parseAnnouncement(bad, src, "nonce"); ok {
		t.Fatal("invalid fingerprint")
	}
}
