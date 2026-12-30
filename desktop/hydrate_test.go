package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

type testSource struct {
	*bytes.Reader
	reads int
}

func (s *testSource) ReadAtContext(ctx context.Context, b []byte, off int64) (int, error) {
	s.reads++
	return s.ReadAt(b, off)
}
func TestHydration(t *testing.T) {
	data := bytes.Repeat([]byte("TailShare"), 300001)
	src := &testSource{Reader: bytes.NewReader(data)}
	h := hydration{source: src, gate: make(chan struct{}, 2)}
	var dst bytes.Buffer
	write := func(off int64, b []byte) error {
		if off%4096 != 0 || len(b) > 1<<20 {
			t.Fatal(off, len(b))
		}
		_, err := dst.Write(b)
		return err
	}
	for _, req := range [][2]int64{{0, 4096}, {4096, src.Size() - 4096}} {
		if err := h.read(t.Context(), req[0], req[1], write); err != nil {
			t.Fatal(err)
		}
	}
	if src.reads != 3 || !bytes.Equal(dst.Bytes(), data) {
		t.Fatal(src.reads)
	}
	for _, req := range [][2]int64{{-4096, 4096}, {1, 4096}, {4096, 7}, {0, src.Size() + 1}, {4096, 1<<63 - 1}} {
		if h.read(t.Context(), req[0], req[1], write) == nil {
			t.Fatal(req)
		}
	}
	if err := h.read(t.Context(), 0, 4096, func(int64, []byte) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
