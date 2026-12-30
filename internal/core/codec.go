package core

import (
	"bufio"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sync"
)

type zeroReader struct{}

func (zeroReader) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Only cache the five negotiated block sizes. Arbitrary tails never
// increase the number of entries.
var zeroSums [5]struct {
	once sync.Once
	sum  string
}

func zeroDigest(n int64) string {
	for i := range zeroSums {
		if n == chunkSize>>i {
			slot := &zeroSums[i]
			slot.once.Do(func() { slot.sum = hashZeros(n) })
			return slot.sum
		}
	}
	return hashZeros(n)
}
func hashZeros(n int64) string {
	h := sha256.New()
	_, _ = io.CopyN(h, zeroReader{}, n)
	return hex.EncodeToString(h.Sum(nil))
}

var fullZeroDigest = sync.OnceValue(func() string { return zeroDigest(chunkSize) })

// Bound simultaneous compressor workspaces and retained encoded bodies.
// Saturation simply sends the original bytes.
var encoders = make(chan struct{}, 2)

const sampleSize = 4096

func validEncoding(coding string, wire, n int64) bool {
	if n <= 0 || n > chunkSize {
		return false
	}
	switch coding {
	case "zero":
		return wire == 0
	case "deflate":
		return wire > 0 && wire < n
	}
	return false
}

// A random sample has about 120 repeated adjacent byte pairs in 4096
// bytes. Skip expensive trial compression for high-entropy input.
func repetitive(sample []byte) bool {
	var seen [1024]uint64
	repeats := 0
	for i := 1; i < len(sample); i++ {
		pair := uint16(sample[i-1])<<8 | uint16(sample[i])
		bit := uint64(1) << (pair & 63)
		if seen[pair>>6]&bit != 0 {
			repeats++
		}
		seen[pair>>6] |= bit
	}
	return repeats > len(sample)/8
}

func encodeChunk(input io.ReadSeeker, n int64, sum string) (string, []byte, func(), error) {
	return encodeBlock(input, n, sum, nil)
}

// Stop compressing as soon as the minimum savings become impossible,
// without growing a bytes.Buffer beyond the reserved payload.
var errCodecFull = errors.New("compressed block exceeds savings threshold")

type codecBuffer struct {
	data []byte
	used int
}

func (b *codecBuffer) Write(p []byte) (int, error) {
	if len(p) > len(b.data)-b.used {
		return 0, errCodecFull
	}
	b.used += copy(b.data[b.used:], p)
	return len(p), nil
}

func encodeBlock(input io.ReadSeeker, n int64, sum string, r *ResourceBudget) (string, []byte, func(), error) {
	if !r.compressionAllowed() {
		return "", nil, nil, nil
	}
	if n == chunkSize && sum == fullZeroDigest() {
		return "zero", nil, nil, nil
	}
	var sample [sampleSize]byte
	part := sample[:min(n, sampleSize)]
	if _, err := io.ReadFull(input, part); err != nil {
		return "", nil, nil, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return "", nil, nil, err
	}
	if n < chunkSize && bytes.Count(part, []byte{0}) == len(part) && sum == zeroDigest(n) {
		return "zero", nil, nil, nil
	}
	if n < sampleSize || !repetitive(part) {
		return "", nil, nil, nil
	}
	// A repeated header alone says little about an archive, image or disk
	// block. Sample the interior before reserving a compressor. Always reset
	// the reader; sampling never substitutes for the full block digest.
	if n >= 8*sampleSize {
		if _, err := input.Seek((n-sampleSize)/2, io.SeekStart); err != nil {
			return "", nil, nil, err
		}
		if _, err := io.ReadFull(input, part); err != nil {
			return "", nil, nil, err
		}
		if _, err := input.Seek(0, io.SeekStart); err != nil {
			return "", nil, nil, err
		}
		if !repetitive(part) {
			return "", nil, nil, nil
		}
	}
	select {
	case encoders <- struct{}{}:
	default:
		return "", nil, nil, nil
	}
	var out bytes.Buffer
	dst := io.Writer(&out)
	var fixed codecBuffer
	var reserved []byte
	if r != nil {
		reserved = r.tryEncode(n)
		if reserved == nil {
			<-encoders
			return "", nil, nil, nil
		}

		fixed.data = reserved[:n-n/8]
		dst = &fixed
	}
	release := func() {
		if r != nil {
			r.put(reserved)
		} else {
			clear(out.Bytes())
		}
		<-encoders
	}
	w, _ := flate.NewWriter(dst, flate.BestSpeed)
	_, err := io.CopyN(w, input, n)
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	if err != nil && err != errCodecFull {
		release()
		return "", nil, nil, err
	}
	if err == errCodecFull || int64(out.Len()) > n-n/8 {
		release()
		_, err = input.Seek(0, io.SeekStart)
		return "", nil, nil, err
	}
	if r != nil {
		return "deflate", fixed.data[:fixed.used], release, nil
	}
	return "deflate", out.Bytes(), release, nil
}

// flate requires a ByteReader to avoid consuming trailing data. Both
// buffered and unread wire bytes must be exhausted at the first stream EOF.
func inflateChunk(dst io.Writer, src io.Reader, wire, n int64) (int64, error) {
	if !validEncoding("deflate", wire, n) {
		return 0, ErrProtocol
	}
	limited := &io.LimitedReader{R: src, N: wire}
	br := bufio.NewReader(limited)
	z := flate.NewReader(br)
	defer z.Close()
	written, err := copyBlock(dst, z, n)
	if err != nil {
		return written, err
	}
	var extra [1]byte
	if count, err := z.Read(extra[:]); count != 0 || err != io.EOF || br.Buffered() != 0 || limited.N != 0 {
		return written, ErrProtocol
	}
	return written, nil
}
