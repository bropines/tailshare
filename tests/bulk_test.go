// SPDX-License-Identifier: AGPL-3.0-only

package tests

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

// TAILSHARE_TEST_100K=1 go test -timeout 45m -v -count=1 -run '^TestBulk100K$' ./tests
// Use a private scratch filesystem with 2 GiB and 210k inodes free. The
// active SDK manifest cap is 4096, so we use 25 real consent decisions.
func TestBulk100K(t *testing.T) {
	if os.Getenv("TAILSHARE_TEST_100K") != "1" {
		t.Skip("set TAILSHARE_TEST_100K=1 to generate 100,000 small files")
	}
	const batchSize, batches = 4000, 25
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := ts.LoadIdentity(filepath.Join(root, "sender.pem"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ts.LoadIdentity(filepath.Join(root, "receiver.pem"))
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	var dials, wire atomic.Int64
	identify := func(_ context.Context, c net.Conn) (string, error) {
		if !c.RemoteAddr().(*net.TCPAddr).IP.IsLoopback() {
			return "", ts.ErrUntrusted
		}
		return "peer", nil
	}
	dial := func(ctx context.Context, peer string) (net.Conn, error) {
		if peer != "peer" {
			return nil, ts.ErrUntrusted
		}
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
		if err != nil {
			return nil, err
		}
		dials.Add(1)
		return countedConn{c, &wire}, nil
	}
	validate := func(ctx context.Context, peer string, c net.Conn) error {
		if peer != "peer" || c.RemoteAddr().String() != addr {
			return ts.ErrUntrusted
		}
		return ctx.Err()
	}
	x, err := ts.New(ts.Config{Certificate: a, MaxStreams: 8, BatchHashWorkers: 4, Identify: identify, Dial: dial, ValidateReuse: validate, Pin: func(string) string { return ts.Fingerprint(b) }, Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	events := make(chan ts.Event, 4)
	y, err := ts.New(ts.Config{Certificate: b, MaxStreams: 8, ParallelSync: true, ReceiveDir: filepath.Join(root, "in"), ReceiptDir: filepath.Join(root, "receipts"), Identify: identify, Dial: dial, Pin: func(string) string { return ts.Fingerprint(a) }, Event: func(ev ts.Event) {
		if ev.Type != "progress" {
			select {
			case events <- ev:
			default:
				t.Errorf("unexpected event overflow %q", ev.Type)
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- y.Serve(ln) }()
	defer func() {
		y.Close()
		if err := <-served; err != nil {
			t.Error(err)
		}
	}()
	payload := func(i int) []byte {
		var v [8]byte
		binary.LittleEndian.PutUint64(v[:], uint64(i))
		hash := sha256.Sum256(v[:])
		return bytes.Repeat(hash[:], 32)
	}
	var elapsed time.Duration
	for batch := range batches {
		src := filepath.Join(root, fmt.Sprintf("src-%d", batch))
		if err := os.Mkdir(src, 0700); err != nil {
			t.Fatal(err)
		}
		items := make([]ts.Item, batchSize)
		for i := range items {
			n := batch*batchSize + i
			name := fmt.Sprintf("%05d.bin", n)
			path := filepath.Join(src, name)
			if err := os.WriteFile(path, payload(n), 0600); err != nil {
				t.Fatal(err)
			}
			items[i] = ts.Item{Path: path, Name: name, MIME: "application/octet-stream"}
		}
		sent := make(chan error, 1)
		start := time.Now()
		go func() { sent <- x.SendBatch(ctx, "peer", items) }()
		var published, accepted string
		for sent != nil || published == "" {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-sent:
				if err != nil {
					t.Fatal(batch, err)
				}
				sent = nil
			case ev := <-events:
				switch ev.Type {
				case "offer":
					if accepted != "" || ev.Kind != "batch" || ev.Count != batchSize || ev.Total != batchSize*1024 {
						t.Fatal("unexpected offer", ev)
					}
					accepted = ev.ID
					if err := y.Accept(ev.ID); err != nil {
						t.Fatal(err)
					}
				case "received":
					if accepted == "" || accepted != ev.ID || ev.Path == "" {
						t.Fatal("unapproved publication", ev)
					}
					published = ev.Path
				default:
					t.Fatal("unexpected receiver state", ev)
				}
			}
		}
		elapsed += time.Since(start)
		entries, err := os.ReadDir(published)
		if err != nil || len(entries) != batchSize {
			t.Fatal(len(entries), err)
		}
		for i, item := range items {
			b, err := os.ReadFile(filepath.Join(published, item.Name))
			if err != nil || !bytes.Equal(b, payload(batch*batchSize+i)) {
				t.Fatal("damaged file", item.Name, err)
			}
		}
		// A normal host exports the complete verified directory out of the inbox.
		if err = os.Rename(published, filepath.Join(root, fmt.Sprintf("dst-%d", batch))); err != nil {
			t.Fatal(err)
		}
		if (batch+1)%5 == 0 {
			t.Logf("%d files verified", (batch+1)*batchSize)
		}
	}
	t.Logf("verified %d files of 1024 bytes in %d batches, SendBatch total %s, %d connections, %d sender wire bytes", batchSize*batches, batches, elapsed, dials.Load(), wire.Load())
}
