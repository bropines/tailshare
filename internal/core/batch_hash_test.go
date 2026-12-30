package core

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Both endpoints must keep evaluating the original authorization request
// when a receiver selects one item, including after a broken PUT.
func TestBatchHashWorkersSelectionInterrupted(t *testing.T) {
	const size = 2 << 20
	const total = 3 * size
	var attempts, opened atomic.Int32
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		c.Authorize = func(r AccessRequest) bool {
			return r.Kind == "batch" && r.Size == total && r.Name == "4 items" && r.Outgoing == (i == 0)
		}
		if i != 0 {
			return
		}
		c.BatchHashWorkers = 4
		c.Resources = &ResourceBudget{}
		c.Diagnostics = true
		dial := c.Dial
		c.Dial = func(ctx context.Context, peer string) (net.Conn, error) {
			conn, err := dial(ctx, peer)
			if err == nil && attempts.Add(1) == 2 {
				return &interrupted{conn, 1 << 20}, nil
			}
			return conn, err
		}
	})
	ctx, cancel := context.WithTimeout(WithTag(context.Background(), "folder"), 10*time.Second)
	defer cancel()
	gate := make(chan struct{})
	dir := t.TempDir()
	items := []Item{{Name: "folder", Dir: true}}
	for i := range 3 {
		name := fmt.Sprintf("%d.bin", i)
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte{byte(i + 1)}, size), 0600); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		items = append(items, Item{Name: "folder/" + name, Open: func() (*os.File, error) {
			if calls.Add(1) == 2 {
				if opened.Add(1) == 2 {
					close(gate)
				}
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return os.Open(path)
		}})
	}
	result := make(chan error, 1)
	go func() {
		names, err := a.SendSelectableBatch(ctx, "peer", items)
		if err == nil && (len(names) != 1 || names[0] != "folder/1.bin") {
			err = fmt.Errorf("selection %v", names)
		}
		result <- err
	}()
	first := a.next(t, "hashing")
	if first.Tag != "folder" || first.Kind != "batch" || !first.Outgoing || first.Total != total || first.Done != 0 || first.Count != 3 || first.Diagnostics == nil {
		t.Fatal(first)
	}
	for last := first; last.Done < total; {
		next := a.next(t, "hashing")
		if next.Done < last.Done || next.Done > total || next.ID != first.ID || next.Diagnostics == nil || next.Diagnostics.Prepare < last.Diagnostics.Prepare {
			t.Fatal(next)
		}
		last = next
	}
	offered := b.next(t, "offer")
	if offered.Total != total || offered.Count != 4 {
		t.Fatal(offered)
	}
	if err := b.AcceptSelection(offered.ID, []int{2}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if attempts.Load() < 4 {
		t.Fatal("missing redial")
	}
	got := fileResult(t, b)
	if got.Type != "received" || got.Count != 1 || got.Total != size {
		t.Fatal(got)
	}
	entries, err := os.ReadDir(filepath.Join(got.Path, "folder"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "1.bin" {
		t.Fatal(entries, err)
	}
	data, err := os.ReadFile(filepath.Join(got.Path, "folder", "1.bin"))
	if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{2}, size)) {
		t.Fatal("bad payload", err)
	}
}

func TestBatchHashWorkersCancellation(t *testing.T) {
	budget := &ResourceBudget{limits: ResourceLimits{MaxHashWorkers: 1}}
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 0 {
			c.Resources = budget
			c.BatchHashWorkers = 4
		}
	})
	if err := budget.hash(a.ctx, a.ctx); err != nil {
		t.Fatal(err)
	}
	defer budget.releaseHash()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("cancelled"), 0600); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- a.SendBatch(ctx, "peer", []Item{{Name: "f", Path: file}}) }()
	a.next(t, "hashing")
	cancel()
	select {
	case err := <-result:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("hash worker stuck behind resource gate")
	}
	if len(b.events) != 0 || budget.Stats().HashWaiters != 0 {
		t.Fatal("leaked work or offer")
	}
	for _, limit := range []int{-1, 5} {
		cfg := a.cfg
		cfg.BatchHashWorkers = limit
		if e, err := New(cfg); err == nil {
			e.Close()
			t.Fatal("bad hash limit", limit)
		}
	}
}

func BenchmarkBatchPreparation(b *testing.B) {
	const count = 32
	dir := b.TempDir()
	data := make([]byte, chunkSize)
	sources := make([]source, count)
	list := make([]entry, count)
	for i := range sources {
		path := filepath.Join(dir, fmt.Sprint(i))
		data[0] = byte(i)
		if err := os.WriteFile(path, data, 0600); err != nil {
			b.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil {
			b.Fatal(err)
		}
		sources[i] = source{item: Item{Path: path}, info: st}
		list[i].Total = chunkSize
	}
	for _, workers := range []int{0, 2, 4} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			e := &Engine{ctx: context.Background(), cfg: Config{BatchHashWorkers: workers, MaxStreams: 32, Event: func(Event) {}}}
			b.SetBytes(count * chunkSize)
			b.ReportAllocs()
			for range b.N {
				if err := e.hashBatch(e.ctx, "peer", "op", sources, list); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestBatchHashWorkersRevokedSelection(t *testing.T) {
	var revoked atomic.Bool
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 0 {
			c.BatchHashWorkers = 2
			return
		}
		c.ReceiptDir = filepath.Join(t.TempDir(), "journal")
		c.Authorize = func(r AccessRequest) bool {
			// A selected subset is below the cap. The originally offered total
			// remains above the cap after policy changes during verification.
			return !revoked.Load() || r.Size <= 4
		}
		c.MarkFile = func(string) error { revoked.Store(true); return nil }
	})
	src := driveFixture(t, []byte("four"))
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := a.SendSelectableBatch(ctx, "peer", []Item{{Name: "one", Path: src.Name()}, {Name: "two", Path: src.Name()}})
		result <- err
	}()
	ev := b.next(t, "offer")
	if err := b.AcceptSelection(ev.ID, []int{1}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != ErrFile || !revoked.Load() {
		t.Fatal("revocation", err)
	}
	if got := fileResult(t, b); got.Type != "failed" || got.Path != "" {
		t.Fatal(got)
	}
	files, err := os.ReadDir(b.cfg.ReceiptDir)
	if err != nil || len(files) != 0 {
		t.Fatal("receipt survived revoked selection", files, err)
	}
}
