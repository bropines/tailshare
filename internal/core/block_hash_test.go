package core

import (
	"context"
	"fmt"
	"os"
	"testing"
)

func hashFixture(t *testing.T, data []byte) source {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err := f.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return source{file: f, info: info}
}

func TestOfferBlockHashes(t *testing.T) {
	ctx := context.Background()
	e := &Engine{ctx: ctx}
	data := make([]byte, 2*chunkSize+17)
	for i := range data {
		data[i] = byte(i % 251)
	}
	for _, size := range []int64{0, 7, chunkSize, chunkSize + 1, 2 * chunkSize, int64(len(data))} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			s := hashFixture(t, data[:size])
			got, err := s.hashFile(ctx, e)
			if err != nil || got != digest(data[:size]) {
				t.Fatal("wrong offer digest", got, err)
			}
			if int64(len(s.hashes)) != (size+chunkSize-1)/chunkSize {
				t.Fatal("wrong index length", len(s.hashes))
			}
			check := func(b block) {
				t.Helper()
				got, err := s.blockHash(ctx, e, s.file, b)
				if err != nil || got != digest(data[b.offset:b.offset+b.n]) {
					t.Fatal("wrong block digest", b, got, err)
				}
			}
			for _, base := range []int64{0, 3} {
				for off := base; off < size; off += chunkSize {
					check(block{offset: off, n: min(size-off, chunkSize)})
				}
			}
			if size > chunkSize {
				check(block{n: chunkSize - 1})
				s.hashes = s.hashes[:1]
				check(block{offset: chunkSize, n: min(size-chunkSize, chunkSize)})
			}
		})
	}
}

type largeHashFixture struct{ os.FileInfo }

func (largeHashFixture) Size() int64 { return 1 << 40 }

func TestOfferBlockHashBoundAndShortRead(t *testing.T) {
	s := hashFixture(t, nil)
	s.info = largeHashFixture{s.info}
	ctx := context.Background()
	if _, err := s.hashFile(ctx, &Engine{ctx: ctx}); err != ErrFile {
		t.Fatal("source shortened before hashing", err)
	}
	if cap(s.hashes) != 32768 {
		t.Fatalf("unexpected hash capacity: %d", cap(s.hashes))
	}
}

func TestOfferBlockHashKeepsOriginalDigest(t *testing.T) {
	ctx := context.Background()
	e := &Engine{ctx: ctx}
	data := make([]byte, chunkSize+1)
	s := hashFixture(t, data)
	if _, err := s.hashFile(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, err := s.file.WriteAt([]byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	b := block{n: chunkSize}
	got, err := s.blockHash(ctx, e, s.file, b)
	if err != nil || got != digest(data[:chunkSize]) {
		t.Fatal("cached digest changed with source", err)
	}
	data[0] = 1
	if got == digest(data[:chunkSize]) {
		t.Fatal("modified payload would pass receiver verification")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.blockHash(cancelled, e, s.file, b); err != context.Canceled {
		t.Fatal("cached digest ignored cancellation", err)
	}
}
