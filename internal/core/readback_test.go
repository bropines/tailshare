package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFinalReadbackDetectsChangedPrefix(t *testing.T) {
	const n = 4*chunkSize + 1
	data := make([]byte, n)
	path := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	e := &Engine{ctx: context.Background(), cfg: Config{ParallelSync: true}}
	r := &reception{ctx: e.ctx, commit: true, targets: []target{{path: path, total: n, hash: digest(data)}}}
	if !e.verify(r) {
		t.Fatal("valid file")
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if e.verify(r) {
		t.Fatal("altered file passed with original size and timestamp")
	}
}

func BenchmarkVerifyReadback(b *testing.B) {
	const n = 128 << 20
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(i)
	}
	path := filepath.Join(b.TempDir(), "bench")
	item := target{path: path, total: n, hash: digest(data)}
	for _, mode := range []string{"serial", "parallel-sync"} {
		b.Run(mode, func(b *testing.B) {
			e := &Engine{ctx: context.Background(), cfg: Config{ParallelSync: mode == "parallel-sync"}}
			b.SetBytes(n)
			b.ReportAllocs()
			for range b.N {
				b.StopTimer()
				if err := os.WriteFile(path, data, 0600); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				if !e.verifyTarget(e.ctx, item, true) {
					b.Fatal("verification failed")
				}
			}
		})
	}
}

func TestParallelBatchReadback(t *testing.T) {
	e := &Engine{ctx: context.Background(), cfg: Config{ParallelSync: true}}
	r := &reception{ctx: e.ctx, batch: true, targets: []target{{}, {}, {}}}
	for _, i := range []int{0, 1} {
		p := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		r.targets[i] = target{path: p, total: 1, hash: digest([]byte("x"))}
	}
	if !e.verify(r) {
		t.Fatal("valid batch")
	}
	for _, i := range []int{0, 1} {
		r.targets[i].hash = digest([]byte("y"))
		if e.verify(r) {
			t.Fatalf("missed corruption in lane %d", i)
		}
		r.targets[i].hash = digest([]byte("x"))
	}
}
