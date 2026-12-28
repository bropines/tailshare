package core

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
)

type countedInput struct {
	io.Reader
	calls int
	max   int
}

func (r *countedInput) Read(p []byte) (int, error) {
	r.calls++
	if r.max > 0 {
		p = p[:min(len(p), r.max)]
	}
	return r.Reader.Read(p)
}

type countedOutput struct {
	buf   bytes.Buffer
	calls int
	fail  bool
}

func (w *countedOutput) Write(b []byte) (int, error) {
	w.calls++
	if w.fail {
		return 0, io.ErrClosedPipe
	}
	return w.buf.Write(b)
}
func TestBulkIO(t *testing.T) {
	data := bytes.Repeat([]byte{0x4f, 0x71}, int(chunkSize)/2)
	makeReq := func(r io.Reader) *http.Request {
		req, err := http.NewRequest("PUT", "https://tailshare/block", r)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = int64(len(data))
		return req
	}
	old, newer := &countedInput{Reader: bytes.NewReader(data)}, &countedInput{Reader: bytes.NewReader(data)}
	var original, bulk countedOutput
	if err := makeReq(old).Write(&original); err != nil {
		t.Fatal(err)
	}
	if err := writeBlockRequest(&bulk, makeReq(newer)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original.buf.Bytes(), bulk.buf.Bytes()) {
		t.Fatal("wire bytes changed")
	}
	if newer.calls > len(data)/bulkBuffer+3 {
		t.Fatal(newer.calls)
	}
	var disk countedOutput
	fragmented := &countedInput{Reader: bytes.NewReader(data), max: 16 << 10}
	n, err := copyBlock(&disk, fragmented, int64(len(data)))
	if err != nil || n != int64(len(data)) || !bytes.Equal(disk.buf.Bytes(), data) || disk.calls != 32 {
		t.Fatal(n, err, disk.calls)
	}
	t.Logf("4 MiB: source reads %d -> %d, HTTP writes %d -> %d, disk writes %d for %d fragments", old.calls, newer.calls, original.calls, bulk.calls, disk.calls, fragmented.calls)
}
func TestBulkIOErrors(t *testing.T) {
	bad := &countedOutput{fail: true}
	if _, err := copyBlock(bad, bytes.NewReader([]byte("x")), 1); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if _, err := copyBlock(io.Discard, bytes.NewReader([]byte("x")), 2); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	req, err := http.NewRequest("PUT", "https://tailshare/block", bytes.NewReader([]byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	if err = writeBlockRequest(bad, req); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
