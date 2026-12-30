//go:build !noquic

package main

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bropines/tailshare"
	tq "github.com/bropines/tailshare/transport/quic"
)

// Keep the production GUI listener, WhoIs check, mTLS and offer/response loop.
// The fake local daemon maps the test peer to its loopback source address.
func TestNativeQUICAndTCPSamePort(t *testing.T) {
	s := toolSession(t)
	_, api := testNetwork(t)
	for _, p := range api.s.Peer {
		p.TailscaleIPs = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(t.TempDir(), "sender.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.pins.update("phone", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.pins.update("phone", tailshare.Fingerprint(cert)); err != nil {
		t.Fatal(err)
	}
	if err := (settings{Quota: 8 << 30, QUIC: true}).save(s.dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	events := make(chan tailshare.Event, 32)
	recv, err := startSession(ctx, api, "", func(_, _ string) (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }, func(e tailshare.Event) bool { events <- e; return true }, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer recv.close()
	addr := netip.MustParseAddrPort(recv.listener.Addr().String())
	pool := tq.NewPool(cert)
	defer pool.Close()
	for _, proto := range []string{"udp", "tcp"} {
		sender, err := tailshare.New(tailshare.Config{Certificate: cert, Pin: func(string) string { return recv.fp }, Event: func(tailshare.Event) {}, Identify: func(context.Context, net.Conn) (string, error) { return "", tailshare.ErrUntrusted }, Dial: func(ctx context.Context, id string) (net.Conn, error) {
			if proto == "udp" {
				return pool.Dial(ctx, id, addr, recv.fp, nil)
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr.String())
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer sender.Close()
		done := make(chan error, 1)
		go func() { done <- sender.SendText(ctx, "self", proto) }()
		received := false
		for !received || done != nil {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-done:
				if err != nil {
					t.Fatal(proto, err)
				}
				done = nil
			case e := <-events:
				switch e.Type {
				case "offer":
					recv.engine.Accept(e.ID)
				case "received":
					if e.Text != proto || !strings.HasPrefix(api.last.Load().(string), proto+" ") {
						t.Fatalf("%v %v", e, api.last.Load().(string))
					}
					received = true
				}
			}
		}
	}
}
