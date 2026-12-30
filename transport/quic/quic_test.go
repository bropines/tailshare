package quic

import (
	"context"
	"crypto/tls"
	"math/rand"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

func identity(t testing.TB) tls.Certificate {
	t.Helper()
	c, err := tailshare.LoadIdentity(filepath.Join(t.TempDir(), "identity.pem"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSDK(t *testing.T) {
	a, b := identity(t), identity(t)
	ap, bp := tailshare.Fingerprint(a), tailshare.Fingerprint(b)
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	var sessions atomic.Int32
	// Let the OS choose UDP separately. Windows can reserve the TCP port
	// number for another UDP endpoint. Fallback uses tcp.Addr() below.
	l, err := Listen("127.0.0.1:0", b, func(fp string) bool { sessions.Add(1); return fp == ap }, tcp)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	events := make(chan tailshare.Event, 32)
	receive, err := tailshare.New(tailshare.Config{
		Certificate: b, Pin: func(id string) string {
			if id == "alice" {
				return ap
			}
			return ""
		},
		Dial: func(context.Context, string) (net.Conn, error) { return nil, tailshare.ErrUntrusted },
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			if !netip.MustParseAddrPort(c.RemoteAddr().String()).Addr().IsLoopback() {
				return "", tailshare.ErrUntrusted
			}
			return "alice", nil
		},
		Event: func(e tailshare.Event) { events <- e },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer receive.Close()
	go receive.Serve(l)
	pool := NewPool(a)
	defer pool.Close()
	endpoint := l.Addr().(*net.UDPAddr).AddrPort()
	var fallback atomic.Int32
	dialTCP := func(ctx context.Context, id string) (net.Conn, error) {
		fallback.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", tcp.Addr().String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if c, err := pool.Dial(ctx, "bob", endpoint, ap, dialTCP); err == nil {
		c.Close()
		t.Fatal("untrusted pin accepted")
	}
	if fallback.Load() != 0 {
		t.Fatal("fallback after pin failure")
	}
	sender, err := tailshare.New(tailshare.Config{
		Certificate: a, Pin: func(id string) string {
			if id == "bob" {
				return bp
			}
			return ""
		},
		Identify: func(context.Context, net.Conn) (string, error) { return "", tailshare.ErrUntrusted },
		Dial: func(ctx context.Context, id string) (net.Conn, error) {
			return pool.Dial(ctx, id, endpoint, bp, dialTCP)
		},
		Event: func(tailshare.Event) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	send := func(text string) {
		t.Helper()
		result := make(chan error, 1)
		go func() { result <- sender.SendText(ctx, "bob", text) }()
		received := false
		for result != nil || !received {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
				result = nil
			case ev := <-events:
				switch ev.Type {
				case "offer":
					if err := receive.Accept(ev.ID); err != nil {
						t.Fatal(err)
					}
				case "received":
					if ev.Text != text {
						t.Fatal("wrong message")
					}
					received = true
				}
			}
		}
	}
	send("first")
	send("second")
	if sessions.Load() != 1 || fallback.Load() != 0 {
		t.Fatalf("sessions=%d fallback=%d", sessions.Load(), fallback.Load())
	}
	blackhole, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blackhole.Close()
	endpoint = blackhole.LocalAddr().(*net.UDPAddr).AddrPort()
	send("TCP after UDP timeout")
	if fallback.Load() == 0 {
		t.Fatal("expected TCP fallback")
	}
}

func TestOneShotReceipt(t *testing.T) {
	a, b := identity(t), identity(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ap, bp := tailshare.Fingerprint(a), tailshare.Fingerprint(b)
	l, err := Listen("127.0.0.1:0", b, func(s string) bool { return s == ap }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	events := make(chan tailshare.Event, 32)
	ack := make(chan struct{}, 1)
	peer := func(context.Context, net.Conn) (string, error) { return "other", nil }
	receiver, err := tailshare.New(tailshare.Config{Certificate: b, Identify: peer, Pin: func(string) string { return ap }, ReceiveDir: t.TempDir(), Event: func(e tailshare.Event) { events <- e }, Dial: func(context.Context, string) (net.Conn, error) { return nil, net.ErrClosed }, OnDelivered: func(string) {
		select {
		case ack <- struct{}{}:
		default:
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	go receiver.Serve(l)
	pool := NewPool(a)
	defer pool.Close()
	sender, err := tailshare.New(tailshare.Config{Certificate: a, Identify: peer, Pin: func(string) string { return bp }, Event: func(tailshare.Event) {}, Dial: func(ctx context.Context, id string) (net.Conn, error) {
		return pool.Dial(ctx, id, l.Addr().(*net.UDPAddr).AddrPort(), bp, nil)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	path := filepath.Join(t.TempDir(), "file")
	buf := make([]byte, 9<<20)
	rand.New(rand.NewSource(11)).Read(buf)
	if err = os.WriteFile(path, buf, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { err := sender.SendFile(ctx, "other", path, "sample", ""); pool.Close(); done <- err }()
	select {
	case ev := <-events:
		if ev.Type != "offer" || receiver.Accept(ev.ID) != nil {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-ack:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = Drain(ctx, l); err != nil {
		t.Fatal(err)
	}
	receiver.Close()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAcceptAfterStopWithQueuedConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 64 {
		a, b := net.Pipe()
		l := &listener{ctx: ctx, err: net.ErrClosed, in: make(chan net.Conn, 1)}
		l.in <- a
		c, err := l.Accept()
		a.Close()
		b.Close()
		if c != nil || err != net.ErrClosed {
			t.Fatalf("connection after stop: %v, %v", c, err)
		}
	}
}
