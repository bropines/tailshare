// SPDX-License-Identifier: AGPL-3.0-only

// Run on a scratch filesystem with at least 22 GiB free (210 GiB for TAILSHARE_TEST_100G).
package tests

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	n "github.com/bropines/tailshare"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type countedConn struct {
	net.Conn
	count *atomic.Int64
}

func (c countedConn) Write(b []byte) (int, error) {
	x, e := c.Conn.Write(b)
	c.count.Add(int64(x))
	return x, e
}
func TestPowerCycle(t *testing.T) {
	mib := 10240
	timeout := 6 * time.Minute
	if os.Getenv("TAILSHARE_TEST_100G") == "1" {
		mib = 102400
		timeout = time.Hour
	} else if os.Getenv("TAILSHARE_TEST_10G") != "1" {
		t.Skip("set TAILSHARE_TEST_10G=1 to generate 10 GiB and interrupt the transfer")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	a, err := n.LoadIdentity(filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := n.LoadIdentity(filepath.Join(dir, "b"))
	if err != nil {
		t.Fatal(err)
	}
	var wire atomic.Int64
	id := func(context.Context, net.Conn) (string, error) { return "peer", nil }
	src := filepath.Join(dir, "file")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	gen := rand.New(rand.NewSource(42))
	for i := 0; i <= mib; i++ {
		gen.Read(buf)
		binary.LittleEndian.PutUint64(buf, uint64(i))
		if i == mib {
			buf = buf[:12345]
		}
		if _, err := io.MultiWriter(f, h).Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "receiver")
	var resources *n.ResourceBudget
	if os.Getenv("TAILSHARE_TEST_BUDGET") == "1" {
		resources, err = n.NewResourceBudget(n.ResourceLimits{BufferBytes: 8 << 20, MaxHashWorkers: 1, Profile: n.PowerEco})
		if err != nil {
			t.Fatal(err)
		}
	}
	for run := 0; run < 2; run++ {
		if resources != nil && run == 1 {
			if err := resources.SetProfile(n.PowerPerformance); err != nil {
				t.Fatal(err)
			}
		}
		lb, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		dial := func(ctx context.Context, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", lb.Addr().String())
			return countedConn{c, &wire}, err
		}
		x, err := n.New(n.Config{MaxFileSize: int64(mib+2048) << 20, MaxInboxBytes: int64(mib+2048) << 20, MaxStreams: 4, Resources: resources, ReceiverFeedback: resources != nil, AdaptiveBlocks: resources != nil, Diagnostics: resources != nil, Certificate: a, Identify: id, Dial: dial, Pin: func(string) string { return n.Fingerprint(b) }, Event: func(e n.Event) {}})
		if err != nil {
			t.Fatal(err)
		}
		events := make(chan n.Event, 1024)
		y, err := n.New(n.Config{MaxFileSize: int64(mib+2048) << 20, MaxInboxBytes: int64(mib+2048) << 20, Resources: resources, ReceiverFeedback: resources != nil, Certificate: b, ReceiveDir: dest, Identify: id, Dial: dial, Pin: func(string) string { return n.Fingerprint(a) }, Event: func(e n.Event) { events <- e }})
		if err != nil {
			t.Fatal(err)
		}
		go y.Serve(lb)
		arrived := make(chan error, 1)
		child, pause := context.WithCancel(ctx)
		wire.Store(0)
		go func() { arrived <- x.SendFile(child, "peer", src, "transfer.bin", "") }()
		var offer n.Event
		select {
		case offer = <-events:
		case err := <-arrived:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if offer.Type != "offer" || y.Accept(offer.ID) != nil {
			t.Fatal(offer)
		}
	wait:
		for {
			select {
			case ev := <-events:
				if resources != nil && ev.Type == "progress" && ev.BlockBytes != 1<<20 {
					t.Fatal("geometry changed", ev.BlockBytes)
				}
				if ev.Type == "progress" && ev.Done >= int64(mib*2/5)<<20 && run == 0 {
					pause()
				}
				if ev.Type == "cancelled" && run == 0 {
					if err := <-arrived; err == nil {
						t.Fatal("cancel")
					}
					p, err := n.ListPartials(dest)
					if err != nil || len(p) != 1 || p[0].Done < int64(mib*2/5)<<20 {
						t.Fatal(p, err)
					}
					if resources != nil && ev.Total == 0 {
						t.Fatal("missing total")
					}
					t.Log("saved", p[0].Done, "wire", wire.Load())
					break wait
				}
				if ev.Type == "received" && run == 1 {
					if err := <-arrived; err != nil {
						t.Fatal(err)
					}
					ff, err := os.Open(ev.Path)
					if err != nil {
						t.Fatal(err)
					}
					got := sha256.New()
					size, err := io.Copy(got, ff)
					ff.Close()
					if err != nil || !bytes.Equal(got.Sum(nil), h.Sum(nil)) || wire.Load() > int64(mib*61/100+54)<<20 {
						t.Fatal(size, err, wire.Load())
					}
					t.Logf("size %d SHA256 %x OK, second wire %d", size, h.Sum(nil), wire.Load())
					break wait
				}
				if ev.Type == "failed" {
					t.Fatal(ev)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		pause()
		y.Close()
		x.Close()
	}
}
