package main

import (
	"context"
	"crypto/sha256"
	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testPath struct {
	net.Listener
	remote from
}

func (p testPath) Accept() (net.Conn, error) {
	c, err := p.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return inbound{c, p.remote}, nil
}

func TestAutoTwoPathsOneOffer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	listener := func(ip from) testPath {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return testPath{l, ip}
	}
	local, overlay := listener("192.168.10.11:4321"), listener("100.64.0.11:4321")
	dial := func(l net.Listener) func(context.Context, string) (net.Conn, error) {
		return func(ctx context.Context, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", l.Addr().String())
			if err != nil {
				return nil, err
			}
			return inbound{c, l.(testPath).remote}, nil
		}
	}
	events := make(chan tailshare.Event, 256)
	build := func(prefix string, out bool) *autoLAN {
		n, _ := testNetwork(t)
		a, err := lan.FromPrefix(netip.MustParsePrefix(prefix))
		if err != nil {
			t.Fatal(err)
		}
		cert, err := tailshare.LoadIdentity(filepath.Join(t.TempDir(), "key"))
		if err != nil {
			t.Fatal(err)
		}
		pins, err := openPins(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		child, stop := context.WithCancel(ctx)
		s := &guiSession{network: n, ctx: ctx, pins: pins, fp: tailshare.Fingerprint(cert)}
		r := &autoLAN{s: s, ctx: child, stop: stop, a: a, last: map[string]string{}, dialLAN: dial(local), dialTS: dial(overlay)}
		s.engine, err = tailshare.New(tailshare.Config{Certificate: cert, Pin: pins.get, ReceiveDir: t.TempDir(), Dial: r.dial, Identify: r.identify, ValidateReuse: r.reuse, OnRoute: r.record, MaxStreams: 1, Event: func(e tailshare.Event) {
			if !out {
				events <- e
				return
			}
			if e.Type == "progress" && e.Done > 0 && e.Done < e.Total {
				stop()
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stop(); s.engine.Close() })
		return r
	}
	a, b := build("192.168.10.11/24", true), build("192.168.10.12/24", false)
	if err := a.s.pins.update("phone", b.s.fp); err != nil {
		t.Fatal(err)
	}
	if err := b.s.pins.update("phone", a.s.fp); err != nil {
		t.Fatal(err)
	}
	d := newDual(ctx, overlay)
	go d.pump(local, b)
	go b.s.engine.Serve(d)
	hint := lan.Peer{ID: b.a.ID(), Fingerprint: b.s.fp}
	a.verify([]lan.Peer{{ID: hint.ID, Name: "phone", Fingerprint: strings.Repeat("a", 64)}})
	if a.route("phone") != "" {
		t.Fatal("untrusted discovery bypassed pairing")
	}
	// Even an accurate advertisement cannot establish a route without mutual TLS.
	if err := b.s.pins.update("phone", ""); err != nil {
		t.Fatal(err)
	}
	if b.known(ctx, "phone") != tailshare.ErrUntrusted {
		t.Fatal("revocation treated as a dropped socket")
	}
	a.verify([]lan.Peer{hint})
	if a.route("phone") != "" {
		t.Fatal("unverified LAN route")
	}
	if err := b.s.pins.update("phone", a.s.fp); err != nil {
		t.Fatal(err)
	}
	a.verify([]lan.Peer{hint})
	if a.route("phone") != hint.ID {
		t.Fatal("missing verified route")
	}
	path := filepath.Join(t.TempDir(), "test.bin")
	data := make([]byte, 12<<20)
	for i := range data {
		data[i] = byte(i >> 18)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.s.engine.SendFile(ctx, "phone", path, "test.bin", "application/octet-stream") }()
	offers := 0
	received := ""
	for done != nil || received == "" {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			done = nil
		case e := <-events:
			switch e.Type {
			case "offer":
				offers++
				if b.actual("phone", false) != "LAN" {
					t.Fatal("offer did not use LAN")
				}
				if err := b.s.engine.Accept(e.ID); err != nil {
					t.Fatal(err)
				}
			case "received":
				received = e.Path
			}
		}
	}
	if offers != 1 || a.ctx.Err() == nil || a.actual("phone", true) != "Tailscale" || b.actual("phone", false) != "Tailscale" {
		t.Fatal("failover did not preserve the accepted transfer", offers, a.actual("phone", true))
	}
	got, err := os.ReadFile(received)
	if err != nil || sha256.Sum256(got) != sha256.Sum256(data) {
		t.Fatal("file mismatch", err)
	}
}

func TestAutoNetworkIdentity(t *testing.T) {
	for _, name := range []string{"vEthernet (WSL)", "Hyper-V Virtual Ethernet Adapter", "docker0", "veth12345", "bridge100"} {
		if !virtualName(name) {
			t.Fatalf("offered %s", name)
		}
	}
	ids := map[string]string{"192.168.1.10": "cafe", "192.168.1.11": "home"}
	if approvedAddress(ids, "home", "192.168.1.10") != "192.168.1.11" {
		t.Fatal("did not follow approved network after DHCP change")
	}
	if approvedAddress(ids, "office", "192.168.1.10") != "" || approvedAddress(ids, "", "") != "" {
		t.Fatal("enabled discovery on an unapproved network")
	}
}

func TestRouteSample(t *testing.T) {
	ms := time.Millisecond
	first := routeSample(slowRoute{}, "A", 120*ms, 15*ms)
	if first.strikes != 1 || routeSample(first, "A", 120*ms, 30*ms).strikes != 2 {
		t.Fatal("hysteresis")
	}
	if routeSample(first, "B", 120*ms, 15*ms).strikes != 1 || routeSample(first, "A", 40*ms, 10*ms).strikes != 0 || routeSample(first, "A", 120*ms, 65*ms).strikes != 0 {
		t.Fatal("did not reset")
	}
}
