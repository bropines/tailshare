package core

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestCodecTransfer(t *testing.T) {
	for _, mode := range []string{"fast", "prehash", "legacy", "eco", "default", "sender", "receiver", "resume"} {
		t.Run(mode, func(t *testing.T) {
			var wire atomic.Int64
			a, b := pairConfigured(t, 0, -1, [2]int{1, 1}, func(i int, c *Config) {
				c.Compression = mode != "default" && !(mode == "sender" && i == 1) && !(mode == "receiver" && i == 0)
				if i != 0 {
					return
				}
				c.DisableFastFiles = mode == "prehash"
				c.LowPower = mode == "eco"
				dial := c.Dial
				c.Dial = func(ctx context.Context, id string) (net.Conn, error) {
					conn, err := dial(ctx, id)
					return countedWire{conn, &wire}, err
				}
			})
			data := make([]byte, 2*chunkSize+17)
			copy(data[chunkSize:], bytes.Repeat([]byte("abcd"), int(chunkSize/4)))
			path := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- a.SendFile(ctx, "peer", path, "file", "") }()
			ev := b.next(t, "offer")
			b.mu.Lock()
			var partial string
			for _, o := range b.pending {
				if mode == "legacy" {
					o.meta.codec = false
				} // Receiver ignores the new header.
				partial = b.piecePath(o)
			}
			b.mu.Unlock()
			if mode == "resume" {
				if err := os.WriteFile(partial, bytes.Repeat([]byte{7}, len(data)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.Accept(ev.ID); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			got := fileResult(t, b)
			if raw, err := os.ReadFile(got.Path); err != nil || !bytes.Equal(raw, data) {
				t.Fatal(got, err)
			}
			rawMode := mode == "legacy" || mode == "eco" || mode == "default" || mode == "sender" || mode == "receiver"
			if n := wire.Load(); rawMode && n < int64(len(data)) || !rawMode && n > 128<<10 {
				t.Fatal("wire bytes", n)
			}
		})
	}
}

func TestCodecExactLength(t *testing.T) {
	data := bytes.Repeat([]byte("test"), 1<<15)
	n := int64(len(data))
	kind, packed, release, err := encodeChunk(bytes.NewReader(data), n, digest(data))
	if release != nil {
		defer release()
	}
	if err != nil || kind != "deflate" {
		t.Fatal(kind, err)
	}
	m := int64(len(packed))
	for _, tc := range []struct{ wire, want int64 }{{m, n - 1}, {m, n + 1}, {m - 1, n}, {m + 1, n}, {m, chunkSize + 1}, {m, 0}} {
		var out bytes.Buffer
		if _, err := inflateChunk(&out, bytes.NewReader(append(bytes.Clone(packed), 0)), tc.wire, tc.want); err == nil || int64(out.Len()) > tc.want {
			t.Fatal(tc, err, out.Len())
		}
	}
	if validEncoding("zero", 1, n) || validEncoding("deflate", 0, n) || validEncoding("deflate", n, n) || validEncoding("unknown", 0, n) {
		t.Fatal("invalid codec accepted")
	}
}

func TestCodecRawFallback(t *testing.T) {
	data := make([]byte, 128<<10)
	rand.New(rand.NewSource(9)).Read(data)
	for _, skip := range []int{0, sampleSize} {
		clear(data[:skip])
		input := bytes.NewReader(data)
		kind, _, release, err := encodeChunk(input, int64(len(data)), digest(data))
		if release != nil {
			release()
		}
		raw, _ := io.ReadAll(input)
		if err != nil || kind != "" || !bytes.Equal(data, raw) {
			t.Fatal(kind, err)
		}
	}
}
