package core

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise real offers, consent, chunk PUTs and delivery receipts. Hold both
// slots inside the first upload's Dial, then release only one of them. The
// later small transfer must run ahead of the already queued bulk transfer.
func TestSmallBehindSlots(t *testing.T) {
	// Exercise distinct peer windows against the same test endpoint, so
	// the large transfer waits at the engine limit, not the peer limit.
	a, b := pairConfigured(t, 0, -1, [2]int{2, 2}, func(i int, c *Config) {
		if i == 0 {
			pin := c.Pin
			c.Pin = func(peer string) string {
				if peer == "other" {
					return pin("peer")
				}
				return pin(peer)
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	waiting := make(chan struct{}, 2)
	permit := make(chan struct{})
	next := make(chan string, 2)
	dial := a.cfg.Dial
	var bulk, queued, small atomic.Int32
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		tag, _ := ctx.Value(tagKey{}).(string)
		switch tag {
		case "bulk":
			// The first dial is the offer. Only the next two are chunks.
			if n := bulk.Add(1); n == 2 || n == 3 {
				waiting <- struct{}{}
				select {
				case <-permit:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		case "queued":
			if queued.Add(1) == 2 {
				next <- tag
			}
		case "small":
			if small.Add(1) == 2 {
				next <- tag
			}
		}
		return dial(ctx, id)
	}

	dir := t.TempDir()
	send := func(name string, data []byte) <-chan error {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		peer := "peer"
		if name == "queued" {
			peer = "other"
		}
		go func() { done <- a.SendFile(WithTag(ctx, name), peer, path, name, "") }()
		offer := b.next(t, "offer")
		if offer.Name != name {
			t.Fatalf("unexpected offer %q", offer.Name)
		}
		if err := b.Accept(offer.ID); err != nil {
			t.Fatal(err)
		}
		return done
	}
	initial := send("bulk", make([]byte, 2*chunkSize))
	for range 2 {
		select {
		case <-waiting:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	large := send("queued", make([]byte, smallFile+1))
	a.uploads.waitForQueue(t, 1)
	data := bytes.Repeat([]byte{0x41}, smallFile)
	urgent := send("small", data)
	a.uploads.waitForQueue(t, 2)

	select {
	case permit <- struct{}{}:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case tag := <-next:
		if tag != "small" {
			t.Fatalf("first free slot went to %q", tag)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait := func(done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait(urgent)
	close(permit)
	wait(initial)
	wait(large)
	a.uploads.assertEmpty(t)
	received := map[string]bool{}
	progress := map[string]int64{}
	for len(received) < 3 {
		var ev Event
		select {
		case ev = <-b.events:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if ev.Type == "progress" {
			if ev.Done < progress[ev.ID] || ev.Done > ev.Total || ev.Path != "" {
				t.Fatal(ev)
			}
			progress[ev.ID] = ev.Done
			continue
		}
		if ev.Type != "received" || received[ev.Name] {
			t.Fatal(ev)
		}
		received[ev.Name] = true
		if ev.Name == "small" {
			if got, err := os.ReadFile(ev.Path); err != nil || !bytes.Equal(got, data) {
				t.Fatal("small payload mismatch", err)
			}
		}
	}
	if !received["small"] || !received["bulk"] || !received["queued"] {
		t.Fatal(received)
	}
}

func TestLocalOpenFailureIsTerminal(t *testing.T) {
	a, _ := pair(t, 0, -1)
	f, err := os.CreateTemp(t.TempDir(), "source")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	opens := 0
	src := source{info: info, item: Item{Open: func() (*os.File, error) {
		opens++
		return nil, os.ErrPermission
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = a.uploadBlock(ctx, "peer", "test", block{}, src, nil)
	if err != ErrFile || opens != 1 {
		t.Fatalf("open count %d, error %v", opens, err)
	}
}

func TestBlockReaderSourceErrors(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want bool
	}{{2, false}, {3, true}} {
		r := blockReader{input: bytes.NewReader([]byte("ok")), left: tc.n}
		buf := make([]byte, 4)
		r.Read(buf)
		r.Read(buf)
		if r.failed != tc.want {
			t.Fatal(tc.n)
		}
	}
	f, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	r := blockReader{input: f, left: 1}
	if _, err = r.Read(make([]byte, 1)); err == nil || !r.failed {
		t.Fatal("missing local read error")
	}
}
