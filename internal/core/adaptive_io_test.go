package core

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Compare source-to-TLS copy sizes independently of the 4 MiB protocol
// geometry. This is warm filesystem cache and mTLS over a local pipe,
// without receiver publication or namespace lookups.
func BenchmarkAdaptiveIO(b *testing.B) {
	for _, size := range []int{16, 32, 64, 128, 256} {
		b.Run(fmt.Sprintf("%dKiB", size), func(b *testing.B) {
			client, server := pair(b, 0, -1)
			file, err := os.Create(filepath.Join(b.TempDir(), "payload"))
			if err != nil {
				b.Fatal(err)
			}
			defer file.Close()
			if _, err := io.CopyN(file, zeroReader{}, chunkSize); err != nil {
				b.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			a, z := net.Pipe()
			defer a.Close()
			defer z.Close()
			deadline, _ := ctx.Deadline()
			a.SetDeadline(deadline)
			z.SetDeadline(deadline)
			done := make(chan error, 1)
			go func() {
				defer z.Close()
				conn, err := server.secure(ctx, z, "peer", true)
				if err != nil {
					done <- err
					return
				}
				br := bufio.NewReader(conn)
				for range b.N {
					req, err := http.ReadRequest(br)
					if err != nil {
						done <- err
						return
					}
					if _, err = copyBlock(io.Discard, req.Body, chunkSize); err != nil {
						done <- err
						return
					}
					req.Body.Close()
				}
				done <- nil
			}()
			conn, err := client.secure(ctx, a, "peer", false)
			if err != nil {
				b.Fatal(err)
			}
			w := bufio.NewWriterSize(conn, size<<10)
			b.SetBytes(chunkSize)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				body := paced{ctx, client.Engine, io.NewSectionReader(file, 0, chunkSize), &blockTiming{disk: true}}
				req, err := http.NewRequest("PUT", "https://tailshare/block", body)
				if err != nil {
					b.Fatal(err)
				}
				req.ContentLength = chunkSize
				if err := req.Write(w); err != nil {
					b.Fatal(err)
				}
				if err := w.Flush(); err != nil {
					b.Fatal(err)
				}
				buf := w.AvailableBuffer()
				clear(buf[:cap(buf)])
			}
			if err := <-done; err != nil {
				b.Fatal(err)
			}
		})
	}
}

func TestEcoRequestIdentical(t *testing.T) {
	makeReq := func() *http.Request {
		req, err := http.NewRequest("PUT", "https://tailshare/block", io.LimitReader(zeroReader{}, chunkSize))
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = chunkSize
		return req
	}
	var normal, eco countedOutput
	if err := writeBlockRequest(&normal, makeReq()); err != nil {
		t.Fatal(err)
	}
	if err := writeBufferedRequest(&eco, makeReq(), &ecoRequestBuffers); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(normal.buf.Bytes(), eco.buf.Bytes()) || eco.calls <= normal.calls || eco.calls > int(chunkSize)/ecoBuffer+2 {
		t.Fatalf("changed body or buffering normal %d eco %d", normal.calls, eco.calls)
	}
}
