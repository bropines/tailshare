package core

import (
	"bytes"
	"context"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type countedWire struct {
	net.Conn
	n *atomic.Int64
}

func (c countedWire) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func TestPartialV2Resume(t *testing.T) {
	for _, mode := range []string{"fast", "prehash", "tree"} {
		t.Run(mode, func(t *testing.T) {
			var wire atomic.Int64
			var final [2]atomic.Pointer[Event]
			a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
				emit := c.Event
				c.Event = func(ev Event) {
					if ev.Type == "progress" && ev.Total > 0 && ev.Done == ev.Total {
						final[i].Store(&ev)
					}
					emit(ev)
				}
				if i == 1 {
					c.MaxInboxBytes = 3 * chunkSize
				}
				if i == 0 {
					c.DisableFastFiles = mode == "prehash"
					dial := c.Dial
					c.Dial = func(ctx context.Context, id string) (net.Conn, error) {
						conn, err := dial(ctx, id)
						return countedWire{conn, &wire}, err
					}
				}
			})
			data := make([]byte, 3*chunkSize)
			rand.New(rand.NewSource(42)).Read(data) // Measure raw bytes without codec savings.
			data[0] = 1
			data[chunkSize] = 2
			data[chunkSize*2] = 3
			src := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(src, data, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			done := make(chan error, 1)
			go func() {
				if mode == "tree" {
					done <- a.SendBatch(ctx, "peer", []Item{{Name: "dir", Dir: true}, {Name: "dir/file", Path: src}})
				} else {
					done <- a.SendFile(ctx, "peer", src, "file", "application/octet-stream")
				}
			}()
			ev := b.next(t, "offer")
			b.mu.Lock()
			var o *offer
			for _, o = range b.pending {
				break
			}
			b.mu.Unlock()
			if o == nil || !o.meta.sparse {
				t.Fatal("no v2 negotiation")
			}
			path := b.piecePath(o)
			// A previous process verified blocks 0 and 2, then block 0 was corrupted on disk.
			fpath := path
			if mode == "tree" {
				fpath = filepath.Join(path, "dir/file")
				if err := os.MkdirAll(filepath.Dir(fpath), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cached := bytes.Clone(data)
			cached[0] = 0
			cached[chunkSize] = 0
			if err := os.WriteFile(fpath, cached, 0600); err != nil {
				t.Fatal(err)
			}
			p := pieceMap{Partial: Partial{pieceKey(path), ev.Name, ev.Kind, 2 * chunkSize, ev.Total}, Bits: []byte{5}}
			if err := p.save(path); err != nil {
				t.Fatal(err)
			}
			dir := b.cfg.ReceiveDir
			cfg := b.cfg
			if err := prepareStorage(&cfg); err != nil {
				t.Fatal(err)
			}
			if ps, err := ListPartials(dir); err != nil || len(ps) != 1 || ps[0] != p.Partial {
				t.Fatal(ps, err)
			}
			if err := b.Accept(ev.ID); err != nil {
				t.Fatal(err)
			}
			got := fileResult(t, b)
			if err := <-done; err != nil || got.Type != "received" {
				t.Fatal(got, err)
			}
			if mode == "tree" {
				got.Path = filepath.Join(got.Path, "dir/file")
			}
			if result, err := os.ReadFile(got.Path); err != nil || !bytes.Equal(data, result) {
				t.Fatal("bad result", err)
			}
			for i := range final {
				last := final[i].Load()
				if last == nil || last.ReusedBytes != chunkSize || last.PayloadBytes != 2*chunkSize {
					t.Fatalf("side %d metrics: %+v", i, last)
				}
			}
			if n := wire.Load(); n < 2*chunkSize || n > 2*chunkSize+1<<20 {
				t.Fatal("expected only two payloads", n)
			}
			if ps, err := ListPartials(dir); err != nil || len(ps) != 0 {
				t.Fatal(ps, err)
			}
		})
	}
}

func TestPartialV2PauseAndDiscard(t *testing.T) {
	for _, mode := range []string{"pause", "receiver-discard", "sender-discard", "loss", "tree-pause"} {
		t.Run(mode, func(t *testing.T) {
			a, b := pairConfigured(t, 0, -1, [2]int{1, 1}, func(i int, c *Config) {
				if i == 0 {
					c.BytesPerSecond = 16 << 20
				}
			})
			path := filepath.Join(t.TempDir(), "sample")
			if err := os.WriteFile(path, bytes.Repeat([]byte{7}, int(3*chunkSize)), 0600); err != nil {
				t.Fatal(err)
			}
			dir := b.cfg.ReceiveDir
			parent, pause := context.WithTimeout(context.Background(), 15*time.Second)
			defer pause()
			ctx, discard := WithDiscardOnCancel(parent)
			defer discard()
			done := make(chan error, 1)
			go func() {
				if mode == "tree-pause" {
					done <- a.SendBatch(ctx, "peer", []Item{{Name: "tree/sample", Path: path}})
				} else {
					done <- a.SendFile(ctx, "peer", path, "sample", "text/plain")
				}
			}()
			ev := b.next(t, "offer")
			if err := b.Accept(ev.ID); err != nil {
				t.Fatal(err)
			}
			b.next(t, "progress")
			if n, err := ClearPartials(dir); n != 0 || err != nil {
				t.Fatal(n, err)
			}
			if ps, err := ListPartials(dir); len(ps) != 0 || err != nil {
				t.Fatal(ps, err)
			}
			switch mode {
			case "receiver-discard":
				if err := b.CancelAndDiscard(ev.ID); err != nil {
					t.Fatal(err)
				}
			case "sender-discard":
				discard()
			case "loss":
				b.Close()
				pause()
			default:
				pause()
			}
			for {
				ev := <-b.events
				if ev.Type == "cancelled" {
					break
				}
				if ev.Type != "progress" {
					t.Fatal(ev)
				}
			}
			if err := <-done; err == nil {
				t.Fatal("delivered")
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				ps, err := ListPartials(dir)
				if err != nil {
					t.Fatal(err)
				}
				files, _ := os.ReadDir(dir)
				if mode == "sender-discard" || mode == "receiver-discard" {
					if len(files) == 0 {
						return
					}
				} else if len(ps) == 1 && ps[0].Done >= chunkSize && ps[0].Done < ev.Total {
					if err = DiscardPartial(dir, ps[0].Key); err != nil {
						t.Fatal(err)
					}
					if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
						t.Fatal(files, err)
					}
					return
				}
				if time.Now().After(deadline) {
					t.Fatal(ps, files)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

func TestPartialV2JournalAdmission(t *testing.T) {
	dir := t.TempDir()
	e := &Engine{cfg: Config{ReceiveDir: dir, MaxInboxBytes: 2048}}
	first := filepath.Join(dir, "."+digest(nil)+".pieces")
	next := filepath.Join(dir, "."+digest([]byte("next"))+".pieces")
	if !e.reserve(first, 1024) {
		t.Fatal("first")
	}
	defer e.release(first)
	for _, suffix := range []string{".map", ".map.tmp"} {
		if err := os.WriteFile(first+suffix, []byte("journal"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !e.reserve(next, 1024) {
		t.Fatal("journal counted twice")
	}
	e.release(next)
	if e.reserve(next, 1025) {
		e.release(next)
		t.Fatal("over quota")
	}
}

func TestSnapshotStableHint(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var previous string
	for i, version := range []string{"same", "same", "updated"} {
		f := driveFixture(t, []byte("selected data"))
		stamp := time.Unix(1600000000+int64(i), 0)
		if err := os.Chtimes(f.Name(), stamp, stamp); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- a.SendSnapshot(ctx, "peer", f, "file", "", version) }()
		ev := b.next(t, "offer")
		b.mu.Lock()
		var hint string
		for _, o := range b.pending {
			hint = o.meta.ResumeKey
		}
		b.mu.Unlock()
		if len(hint) != 64 || i == 1 && hint != previous || i == 2 && hint == previous {
			t.Fatal("resume hint", i, hint)
		}
		previous = hint
		if err := b.Reject(ev.ID); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != ErrRejected {
			t.Fatal(err)
		}
	}
}

func TestSpeedSkipsReusedChunks(t *testing.T) {
	sample := speedSample{start: time.Now().Add(-time.Second)}
	ev := Event{Done: 2 * chunkSize, Total: 2 * chunkSize, ReusedBytes: 2 * chunkSize, ETASeconds: 17}
	if !sample.update(&ev) || ev.BytesPerSecond != 0 || ev.ETASeconds != 0 {
		t.Fatal(ev)
	}
	ev.Done += chunkSize
	ev.Total = ev.Done
	if !sample.update(&ev) || ev.BytesPerSecond <= 0 || ev.BytesPerSecond > chunkSize {
		t.Fatal(ev)
	}
}
