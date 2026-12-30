package core

import (
	"bufio"
	"io"
	"net/http"
	"sync"
)

// Request.Write normally supplies a 4 KiB bufio.Writer. Give bulk PUTs a
// larger one so its ReadFrom calls do fewer source reads and TLS writes.
// Small requests and paced sends retain the original flush granularity.
const bulkBuffer = 64 << 10
const ecoBuffer = 32 << 10

var requestBuffers = sync.Pool{New: func() any { return bufio.NewWriterSize(io.Discard, bulkBuffer) }}

var ecoRequestBuffers = sync.Pool{New: func() any { return bufio.NewWriterSize(io.Discard, ecoBuffer) }}

func writeBlockRequest(dst io.Writer, req *http.Request) error {
	return writeBufferedRequest(dst, req, &requestBuffers)
}

func writeBufferedRequest(dst io.Writer, req *http.Request, pool *sync.Pool) error {
	w := pool.Get().(*bufio.Writer)
	w.Reset(dst)
	err := req.Write(w)
	if err == nil {
		err = w.Flush()
	}
	// Never retain an active connection or payload in a pooled writer.
	w.Reset(io.Discard)
	buf := w.AvailableBuffer()
	clear(buf[:cap(buf)])
	pool.Put(w)
	return err
}

// HTTP bounds the reader by Content-Length. Gather short TLS reads into
// the existing pooled buffer before updating the hash and writing to disk.
// A partial block is never acknowledged. The caller retries it from offset 0.
func copyBlock(dst io.Writer, src io.Reader, n int64) (int64, error) {
	buf := buffers.Get().(*[128 << 10]byte)
	defer releaseBuffer(buf)
	var done int64
	for done < n {
		part := buf[:min(n-done, int64(len(buf)))]
		if _, err := io.ReadFull(src, part); err != nil {
			return done, err
		}
		m, err := dst.Write(part)
		done += int64(m)
		if err != nil {
			return done, err
		}
		if m != len(part) {
			return done, io.ErrShortWrite
		}
	}
	return done, nil
}
