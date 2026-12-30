package quic

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

func TestReceiveWindows(t *testing.T) {
	for _, w := range []ReceiveWindows{
		{},
		{64 << 10, 64 << 10, 64 << 10, 64 << 10},
		{1 << 20, 8 << 20, 4 << 20, 32 << 20},
	} {
		if err := w.validate(); err != nil {
			t.Fatal(w, err)
		}
		for _, incoming := range []int64{-1, 56} {
			c := w.config(incoming)
			if c.InitialStreamReceiveWindow != w.InitialStream || c.InitialConnectionReceiveWindow != w.InitialConnection ||
				c.MaxStreamReceiveWindow != w.MaxStream || c.MaxConnectionReceiveWindow != w.MaxConnection ||
				c.MaxIdleTimeout != time.Minute || c.MaxIncomingStreams != incoming || c.MaxIncomingUniStreams != -1 {
				t.Fatalf("wrong config for %+v", w)
			}
		}
	}
}

func TestInvalidReceiveWindows(t *testing.T) {
	for _, w := range []ReceiveWindows{
		{InitialStream: 64 << 10},
		{1, 1 << 20, 2 << 20, 4 << 20},
		{2 << 20, 4 << 20, 2 << 20, 4 << 20},
		{1 << 20, 1 << 19, 2 << 20, 4 << 20},
		{1 << 20, 9 << 20, 2 << 20, 10 << 20},
		{1 << 20, 1 << 20, 1 << 19, 4 << 20},
		{1 << 20, 1 << 20, 5 << 20, 6 << 20},
		{1 << 20, 1 << 20, 3 << 20, 2 << 20},
		{1 << 20, 4 << 20, 2 << 20, 3 << 20},
		{1 << 20, 4 << 20, 2 << 20, ^uint64(0)},
	} {
		if p, err := NewPoolWithWindows(tls.Certificate{}, w); err == nil {
			p.Close()
			t.Fatalf("pool accepted %+v", w)
		}
		if l, err := ListenWithWindows("127.0.0.1:0", tls.Certificate{}, nil, nil, w); err == nil {
			l.Close()
			t.Fatalf("listener accepted %+v", w)
		}
	}
}

// Use real pinned UDP sessions. The inner SDK TLS, storage and hashing are
// intentionally outside this transport-only comparison.
func windowLoopback(t testing.TB, w ReceiveWindows) (*Pool, net.Listener, route) {
	t.Helper()
	a, b := identity(t), identity(t)
	ap := tailshare.Fingerprint(a)
	ln, err := ListenWithWindows("127.0.0.1:0", b, func(pin string) bool { return pin == ap }, nil, w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	p, err := NewPoolWithWindows(a, w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	k := route{"peer", tailshare.Fingerprint(b), ln.Addr().(*net.UDPAddr).AddrPort()}
	if _, err := p.get(t.Context(), k); err != nil {
		t.Fatal(err)
	}
	return p, ln, k
}

// Each stream writes a request and reads a response. Both ends have to
// finish, so buffered writes alone cannot make the measured transfer pass.
func exchange(t testing.TB, p *Pool, l net.Listener, k route, n int, request, response []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	until, _ := ctx.Deadline()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	done := make(chan error, 2*n)
	send := func(c net.Conn, b []byte) error {
		got, err := c.Write(b)
		if err == nil && got != len(b) {
			return io.ErrShortWrite
		}
		return err
	}
	client := func() error {
		c, err := p.Dial(ctx, k.peer, k.addr, k.pin, nil)
		if err != nil {
			return err
		}
		defer c.Close()
		if err := c.SetDeadline(until); err != nil {
			return err
		}
		if err = send(c, request); err != nil {
			return err
		}
		_, err = io.CopyN(io.Discard, c, int64(len(response)))
		return err
	}
	server := func() error {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		defer c.Close()
		if err := c.SetDeadline(until); err != nil {
			return err
		}
		if _, err := io.CopyN(io.Discard, c, int64(len(request))); err != nil {
			return err
		}
		return send(c, response)
	}
	for range n {
		go func() { done <- server() }()
		go func() { done <- client() }()
	}
	for range 2 * n {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestSmallWindowsBothDirections(t *testing.T) {
	p, l, k := windowLoopback(t, ReceiveWindows{64 << 10, 64 << 10, 128 << 10, 128 << 10})
	block := make([]byte, 1<<20)
	exchange(t, p, l, k, 4, block, block)
}

func BenchmarkReceiveWindows(b *testing.B) {
	for _, lanes := range []int{1, 8, 32} {
		for _, tc := range []struct {
			name string
			w    ReceiveWindows
		}{
			{"default", ReceiveWindows{}},
			{"wide", ReceiveWindows{1 << 20, 8 << 20, 4 << 20, 32 << 20}},
		} {
			b.Run(fmt.Sprintf("%d/%s", lanes, tc.name), func(b *testing.B) {
				p, l, k := windowLoopback(b, tc.w)
				block, ack := make([]byte, 4<<20), []byte{1}
				b.SetBytes(int64(lanes * len(block)))
				b.ReportAllocs()
				for b.Loop() {
					exchange(b, p, l, k, lanes, block, ack)
				}
			})
		}
	}
}
