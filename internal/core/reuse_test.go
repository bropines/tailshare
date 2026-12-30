package core

import (
	"context"
	"errors"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// Count physical TCP connections, including the independent offer and finish.
func TestChunkConnections(t *testing.T) {
	for _, mode := range []string{"reuse", "legacy", "revoked", "lost-ack", "retired", "idle-close"} {
		t.Run(mode, func(t *testing.T) {
			a, b := pairLimits(t, 0, -1, [2]int{1, 1})
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var dials, validations atomic.Int32
			dial := a.cfg.Dial
			a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				c, err := dial(ctx, id)
				n := dials.Add(1)
				if err == nil && n == 2 && mode == "lost-ack" {
					return &loseResponse{Conn: c}, nil
				}
				return c, err
			}
			a.cfg.ValidateReuse = func(_ context.Context, _ string, c net.Conn) error {
				if validations.Add(1) == 1 && mode == "idle-close" {
					c.Close()
				}
				if mode == "retired" && validations.Load() == 1 {
					return net.ErrClosed
				}
				if mode == "revoked" {
					return ErrUntrusted
				}
				return nil
			}
			if mode == "legacy" {
				a.cfg.ValidateReuse = nil
			}
			file := filepath.Join(t.TempDir(), "blob")
			first := []byte("hello")
			if mode == "lost-ack" {
				first = make([]byte, chunkSize)
				rand.New(rand.NewSource(42)).Read(first) // Trigger the wire byte threshold.
			}
			if err := os.WriteFile(file, first, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(file, 3*chunkSize+1); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- a.SendFile(ctx, "peer", file, "blob", "") }()
			if err := b.Accept(b.next(t, "offer").ID); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if mode == "revoked" {
				if !errors.Is(err, ErrUntrusted) || validations.Load() != 1 {
					t.Fatal(err, validations.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			ev := fileResult(t, b)
			if ev.Type != "received" || ev.Done != 3*chunkSize+1 {
				t.Fatal(ev)
			}
			expected := map[string]int32{"reuse": 3, "legacy": 6, "lost-ack": 4, "idle-close": 4, "retired": 4}[mode]
			if dials.Load() != expected {
				t.Fatalf("got %d dials want %d", dials.Load(), expected)
			}
			if mode == "reuse" && validations.Load() != 3 {
				t.Fatal(validations.Load())
			}
		})
	}
}

// Lose the first server response after the full encrypted block is sent.
type loseResponse struct {
	net.Conn
	sent int
	lost atomic.Bool
}

func (c *loseResponse) Write(p []byte) (int, error) {
	n, e := c.Conn.Write(p)
	c.sent += n
	return n, e
}
func (c *loseResponse) Read(p []byte) (int, error) {
	n, e := c.Conn.Read(p)
	if c.sent >= int(chunkSize) && n > 0 && !c.lost.Swap(true) {
		c.Conn.Close()
		return 0, net.ErrClosed
	}
	return n, e
}

// Compare identical transfers in one binary. The delay models a 5 ms
// connection setup cost only. It is not a WAN throughput simulation.
func BenchmarkSmallFileBatch(b *testing.B) {
	for _, reuse := range []bool{false, true} {
		name := "fresh"
		if reuse {
			name = "reuse"
		}
		b.Run(name, func(b *testing.B) {
			a, z := pairLimits(b, 0, -1, [2]int{4, 4})
			if !reuse {
				a.cfg.ValidateReuse = nil
			}
			var dials atomic.Int64
			dial := a.cfg.Dial
			a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				dials.Add(1)
				if err := pause(ctx, 5*time.Millisecond); err != nil {
					return nil, err
				}
				return dial(ctx, id)
			}
			input := filepath.Join(b.TempDir(), "source")
			if err := os.WriteFile(input, make([]byte, 4096), 0600); err != nil {
				b.Fatal(err)
			}
			items := make([]Item, 256)
			for i := range items {
				items[i] = Item{Path: input, Name: strconv.Itoa(i) + ".dat"}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				done := make(chan error, 1)
				go func() { done <- a.SendBatch(ctx, "peer", items) }()
				received := false
				for !received || done != nil {
					select {
					case err := <-done:
						if err != nil {
							b.Fatal(err)
						}
						done = nil
					case <-a.events:
					case ev := <-z.events:
						switch ev.Type {
						case "offer":
							if err := z.Accept(ev.ID); err != nil {
								b.Fatal(err)
							}
						case "received":
							received = true
						case "progress":
						default:
							b.Fatal(ev.Type)
						}
					}
				}
			}
			b.ReportMetric(float64(dials.Load())/float64(b.N), "connections/op")
		})
	}
}
