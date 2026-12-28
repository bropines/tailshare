package core

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBudget(t *testing.T) {
	for _, c := range []struct {
		local, remote int
		rate          int64
		want          int
	}{
		{32, 32, 0, 32}, {32, 0, 0, 4}, {2, 32, 0, 2}, {32, 3, 0, 3}, {32, 32, 48 << 20, 6}, {32, 32, 64 << 10, 1},
	} {
		got := streamBudget(Config{MaxStreams: c.local, BytesPerSecond: c.rate}, c.remote)
		if got != c.want {
			t.Fatalf("%+v => %d", c, got)
		}
	}
	a, _ := pair(t, 0, -1)
	for _, n := range []int{-1, 33} {
		cfg := a.cfg
		cfg.MaxStreams = n
		if e, err := New(cfg); err == nil {
			e.Close()
			t.Fatalf("invalid limit %d", n)
		}
	}
}

// Hold the final 32 requests at a barrier after TCP connect. No timing
// assumptions about the host's network speed or Go's scheduler.
func TestThirtyTwoStreams(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	input := filepath.Join(dir, "fixture")
	if err := os.WriteFile(input, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	var items []Item
	// 28 acknowledgements grow the initial 4 workers to 32.
	for i := range 60 {
		items = append(items, Item{Path: input, Name: fmt.Sprintf("%02d.txt", i)})
	}
	dial := a.cfg.Dial
	var attempts, held atomic.Int32
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	defer release()
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		c, err := dial(ctx, id)
		if err != nil {
			return nil, err
		}
		n := attempts.Add(1)
		if n > 29 && n <= 61 {
			if held.Add(1) == 32 {
				release()
			}
			select {
			case <-gate:
			case <-ctx.Done():
				c.Close()
				return nil, ctx.Err()
			}
		}
		return c, nil
	}
	sent := make(chan error, 1)
	go func() { sent <- a.SendBatch(ctx, "peer", items) }()
	ev := b.next(t, "offer")
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if held.Load() != 32 {
		t.Fatal(held.Load())
	}
	got := fileResult(t, b)
	if got.Type != "received" || got.Done != 300 || got.Count != 60 {
		t.Fatal(got)
	}
	for _, item := range items {
		v, err := os.ReadFile(filepath.Join(got.Path, item.Name))
		if err != nil || string(v) != "ready" {
			t.Fatal(item.Name, err)
		}
	}
}

// BenchmarkLoopbackFile includes source hashing, TCP, mutual TLS, journal
// updates, destination verification and final sync. No Tailscale or SOCKS.
func BenchmarkLoopbackFile(b *testing.B) {
	const size = 256 << 20
	path := filepath.Join(b.TempDir(), "payload")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		b.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		b.Fatal(err)
	}
	for _, streams := range []int{1, 4, 8, 16, 32} {
		b.Run(fmt.Sprint(streams), func(b *testing.B) {
			a, z := pairLimits(b, 0, -1, [2]int{streams, 32})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				for {
					select {
					case <-a.events:
					case <-ctx.Done():
						return
					}
				}
			}()
			b.SetBytes(size)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				done := make(chan error, 1)
				go func() { done <- a.SendFile(ctx, "peer", path, "payload", "") }()
				var dest string
				for dest == "" || done != nil {
					select {
					case err := <-done:
						if err != nil {
							b.Fatal(err)
						}
						done = nil
					case ev := <-z.events:
						switch ev.Type {
						case "offer":
							if err := z.Accept(ev.ID); err != nil {
								b.Fatal(err)
							}
						case "received":
							dest = ev.Path
						case "failed":
							b.Fatal(ev)
						}
					}
				}
				if err := os.Remove(dest); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestAsymmetricDuplex(t *testing.T) {
	a, b := pairLimits(t, 0, -1, [2]int{32, 1})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	results := make(chan error, 4)
	want := map[string]node{}
	for i, sender := range []node{a, b, a, b} {
		name := fmt.Sprintf("payload-%d", i)
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, chunkSize+17); err != nil {
			t.Fatal(err)
		}
		want[name] = []node{b, a}[i%2]
		go func() { results <- sender.SendFile(ctx, "peer", path, name, "") }()
	}
	handle := func(n node, ev Event) {
		switch ev.Type {
		case "offer":
			if err := n.Accept(ev.ID); err != nil {
				t.Fatal(err)
			}
		case "received":
			f, err := os.Open(ev.Path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var buf [9]byte
			if _, err := f.Read(buf[:]); err != nil || want[string(buf[:])] != n || ev.Done != chunkSize+17 {
				t.Fatal(ev, err)
			}
			delete(want, string(buf[:]))
		case "progress":
		default:
			t.Fatal(ev)
		}
	}
	for sent := 0; sent < 4 || len(want) > 0; {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
			sent++
		case ev := <-a.events:
			handle(a, ev)
		case ev := <-b.events:
			handle(b, ev)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

// BenchmarkFreshSession measures a TCP connection, mutual TLS and one
// authenticated probe, including the response, with loopback transport.
func BenchmarkFreshSession(b *testing.B) {
	a, _ := pair(b, 0, -1)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := a.Probe(ctx, "peer"); err != nil {
			b.Fatal(err)
		}
	}
}
