package main

import (
	"net"
	"net/netip"
	"testing"
)

type datagramPeer struct{ net.Conn }

func (datagramPeer) RemoteAddr() net.Addr {
	return net.UDPAddrFromAddrPort(netip.MustParseAddrPort("100.64.0.11:54321"))
}
func TestOptIn(t *testing.T) {
	o, err := parseCLI("send", []string{"--peer", "phone", "file", "x"})
	if err != nil || o.quic || o.compress || o.eco || o.compressSet {
		t.Fatal(o, err)
	}
	o, err = parseCLI("send", []string{"--peer", "phone", "--compress=false", "--eco", "file", "x"})
	if err != nil || !o.compressSet || !o.eco || o.compress {
		t.Fatal(o, err)
	}
	_, err = parseCLI("send", []string{"--peer", "phone", "--quic", "file", "x"})
	if quicAvailable != (err == nil) {
		t.Fatal(err)
	}
	if _, err = parseCLI("send", []string{"--peer", "phone", "--quic", "--lan", "192.168.1.1", "file", "x"}); err == nil {
		t.Fatal("mixed routes")
	}
	n, a := testNetwork(t)
	if _, err = n.identify(t.Context(), datagramPeer{}); err != nil || a.last.Load() != "udp 100.64.0.11:54321" {
		t.Fatal(err, a.last.Load())
	}
}
