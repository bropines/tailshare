package core

import (
	"bytes"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestSparseZeroDirtyAndPartial(t *testing.T) {
	for _, tt := range []struct {
		name string
		size int64
	}{
		{"new", 0}, {"partial", chunkSize / 2}, {"inside", chunkSize + 8192},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "file"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			const off = 175
			old := bytes.Repeat([]byte{0x71}, int(tt.size))
			if _, err = f.Write(old); err != nil {
				t.Fatal(err)
			}
			if _, err = storeZeroBlock(f, off, chunkSize, digest([]byte("invalid"))); err != ErrFile {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(f.Name()); err != nil || !bytes.Equal(raw, old) {
				t.Fatal("failed hash modified content", err)
			}
			if n, err := storeZeroBlock(f, off, chunkSize, fullZeroDigest()); err != nil || n != chunkSize {
				t.Fatal(n, err)
			}
			want := make([]byte, max(tt.size, off+chunkSize))
			copy(want, old)
			clear(want[off : off+chunkSize])
			if raw, err := os.ReadFile(f.Name()); err != nil || !bytes.Equal(raw, want) {
				t.Fatal("stale or adjacent bytes", err)
			}
		})
	}
	const tail = 317
	if _, err := storeZeroBlock(nil, 0, tail, fullZeroDigest()); err != ErrFile {
		t.Fatal("unverified duplicate", err)
	}
	if n, err := storeZeroBlock(nil, 0, tail, zeroDigest(tail)); err != nil || n != tail {
		t.Fatal(n, err)
	}
}

func TestSparseZeroParallel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	written := make(chan error, 4)
	for i := range 4 {
		go func() {
			off := int64(i) * chunkSize
			if i%2 == 0 {
				_, err := storeZeroBlock(f, off, chunkSize, fullZeroDigest())
				written <- err
			} else {
				_, err := f.WriteAt(bytes.Repeat([]byte{0x38}, int(chunkSize)), off)
				written <- err
			}
		}()
	}
	for range 4 {
		if err := <-written; err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || int64(len(raw)) != 4*chunkSize {
		t.Fatal(err, len(raw))
	}
	for i := range int64(4) {
		v := byte(0)
		if i%2 != 0 {
			v = 0x38
		}
		if bytes.Count(raw[i*chunkSize:(i+1)*chunkSize], []byte{v}) != int(chunkSize) {
			t.Fatal("adjacent range changed", i)
		}
	}
}

type sampledInput struct {
	*bytes.Reader
	consumed int
}

func (s *sampledInput) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	s.consumed += n
	return n, err
}

func TestCodecSkipHeaderOnly(t *testing.T) {
	data := make([]byte, 128<<10)
	rand.New(rand.NewSource(11)).Read(data[sampleSize:])
	r := &sampledInput{Reader: bytes.NewReader(data)}
	coding, _, release, err := encodeChunk(r, int64(len(data)), digest(data))
	if release != nil {
		defer release()
	}
	if err != nil || coding != "" || release != nil || r.consumed != 2*sampleSize {
		t.Fatal(coding, err, r.consumed)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("incorrect raw fallback", err)
	}
}

func BenchmarkZeroBlock(b *testing.B) {
	f, err := os.Create(filepath.Join(b.TempDir(), "file"))
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	if err = f.Truncate(chunkSize); err != nil {
		b.Fatal(err)
	}
	sum := fullZeroDigest()
	for _, mode := range []string{"write", "sparse"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				if mode == "write" {
					if _, err := copyBlock(io.NewOffsetWriter(f, 0), zeroReader{}, chunkSize); err != nil {
						b.Fatal(err)
					}
				} else if _, err := storeZeroBlock(f, 0, chunkSize, sum); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
