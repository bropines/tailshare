package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

// Interrupt only connections owned by this test. Never alter host routes,
// the firewall, existing profiles or real network interfaces.
type testOutage struct {
	bytes   atomic.Int64
	until   atomic.Int64
	resets  atomic.Int32
	refused atomic.Int32
}
type testConn struct {
	net.Conn
	outage *testOutage
}

func (c *testConn) Write(p []byte) (int, error) {
	o := c.outage
	if o.bytes.Load() >= 96<<20 {
		o.until.CompareAndSwap(0, time.Now().Add(1500*time.Millisecond).UnixNano())
	}
	if time.Now().UnixNano() < o.until.Load() {
		o.resets.Add(1)
		c.Close()
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Write(p)
	o.bytes.Add(int64(n))
	return n, err
}
func (o *testOutage) dial(ctx context.Context, id string) (net.Conn, error) {
	if time.Now().UnixNano() < o.until.Load() {
		o.refused.Add(1)
		return nil, errors.New("test-only offline interval")
	}
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", id)
	if err != nil {
		return nil, err
	}
	return &testConn{c, o}, nil
}

func TestLargeDesktopRecoveryAndPriority(t *testing.T) {
	if os.Getenv("TAILSHARE_TEST_LARGE") != "1" {
		t.Skip("set TAILSHARE_TEST_LARGE=1 to exercise >2 GiB over loopback")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	const total int64 = 2<<30 + 12345
	dir := t.TempDir()
	input := filepath.Join(dir, "large.bin")
	file, err := os.Create(input)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately different 1 MiB blocks reveal duplication and misplaced offsets.
	h := sha256.New()
	block := make([]byte, 1<<20)
	for pos := int64(0); pos < total; pos += int64(len(block)) {
		copy(block, fmt.Sprintf("TailShare-P4-%016x", pos))
		b := block[:min(total-pos, int64(len(block)))]
		h.Write(b)
		if _, err = file.Write(b); err != nil {
			file.Close()
			t.Fatal(err)
		}
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(dir, "tiny.txt")
	if err = os.WriteFile(tiny, []byte("fast"), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	id := l.Addr().String()
	var outage testOutage
	events := make(chan tailshare.Event, 1024)
	makeSide := func(label string) (*console, string) {
		cert, e := tailshare.LoadIdentity(filepath.Join(dir, label+".pem"))
		if e != nil {
			t.Fatal(e)
		}
		pins := &pinStore{pins: map[string]string{}}
		c := &console{out: io.Discard, pins: pins, result: make(chan result, 5), notify: func(string) {}}
		c.engine, e = tailshare.New(tailshare.Config{
			ReceiveDir: filepath.Join(dir, label), Certificate: cert, BytesPerSecond: 48 << 20,
			Pin: pins.get, Dial: outage.dial,
			Identify: func(context.Context, net.Conn) (string, error) { return "sender", nil },
			Event: func(e tailshare.Event) {
				select {
				case events <- e:
				case <-ctx.Done():
				}
			},
		})
		if e != nil {
			t.Fatal(e)
		}
		return c, tailshare.Fingerprint(cert)
	}
	a, afp := makeSide("a")
	b, bfp := makeSide("b")
	a.pins.pins[id] = bfp
	b.pins.pins["sender"] = afp
	go b.engine.Serve(l)
	defer func() { cancel(); a.cancelAll(); a.engine.Close(); a.workers.Wait(); b.engine.Close() }()
	send := func(kind, value string) {
		if err := a.transfer(ctx, []string{kind, id, value}); err != nil {
			t.Fatal(err)
		}
	}
	send("file", input)
	var urgent, linkDone, tinyDone bool
	var offers, acks int
	var received string
	var last int64
	for acks < 3 || received == "" {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case r := <-a.result:
			if r.msg != "Delivered." {
				t.Fatal(r.msg)
			}
			a.finish(ctx, r)
			acks++
		case e := <-events:
			switch e.Type {
			case "offer":
				offers++
				if err = b.engine.Accept(e.ID); err != nil {
					t.Fatal(err)
				}
			case "progress":
				if e.Total != total || !e.Outgoing {
					continue
				}
				if e.Done < last || e.Done > total {
					t.Fatalf("invalid progress %d→%d", last, e.Done)
				}
				last = e.Done
				if !urgent && e.Done >= 128<<20 {
					if outage.refused.Load() == 0 || outage.resets.Load() == 0 {
						t.Fatal("outage not exercised")
					}
					t.Logf("Restored without new offer at %d bytes after %d broken streams and %d refused redials", last, outage.resets.Load(), outage.refused.Load())
					urgent = true
					send("send", "tg://resolve?domain=test")
					send("file", tiny)
				}
			case "received":
				switch {
				case e.Total == total:
					if !linkDone || !tinyDone {
						t.Fatal("interactive traffic waited for the large transfer")
					}
					received = e.Path
				case e.URL != "":
					linkDone = e.URL == "tg://resolve?domain=test"
					t.Logf("Link received while large at %d", last)
				case e.Path != "":
					b, err := os.ReadFile(e.Path)
					tinyDone = err == nil && string(b) == "fast"
					t.Logf("Tiny file received while large at %d", last)
				}
			default:
				t.Fatalf("unexpected %s", e.Type)
			}
		}
	}
	if offers != 3 || outage.bytes.Load() >= total+64<<20 {
		t.Fatalf("possible restart: offers %d bytes %d", offers, outage.bytes.Load())
	}
	in, err := os.Open(received)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, in)
	if err != nil || n != total || !bytes.Equal(sum.Sum(nil), h.Sum(nil)) {
		t.Fatalf("wrong result %d %v", n, err)
	}
	t.Logf("Verified %d bytes SHA256 %x, network bytes including TLS %d", n, sum.Sum(nil), outage.bytes.Load())
}
