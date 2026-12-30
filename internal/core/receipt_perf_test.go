package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Each iteration stages a new record in a populated journal. Abort it to
// preserve the same directory occupancy throughout the measurement.
func BenchmarkReceiptStage(b *testing.B) {
	for _, dirs := range []int{1, 4} {
		b.Run(fmt.Sprintf("journals=%d", dirs), func(b *testing.B) {
			engines := make([]*Engine, dirs)
			for i := range engines {
				dir := b.TempDir()
				engines[i] = &Engine{cfg: Config{ReceiveDir: b.TempDir(), ReceiptDir: dir}}
				for n := range 400 {
					if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%064x.receipt", n)), nil, 0600); err != nil {
						b.Fatal(err)
					}
				}
			}
			var next atomic.Uint64
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					n := next.Add(1)
					e := engines[n%uint64(dirs)]
					id := fmt.Sprintf("%032x", n)
					o := &offer{peer: "peer", localID: id, meta: message{ID: id}}
					p, err := e.stageReceipt(o, "", filepath.Join(e.cfg.ReceiveDir, id+".bin"))
					if err != nil {
						b.Error(err)
						return
					}
					e.finishReceipt(p, false)
				}
			})
		})
	}
}

func TestReceiptConcurrentCapacity(t *testing.T) {
	dir := t.TempDir()
	inbox := t.TempDir()
	for i := range receiptLimit - 1 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%064x.receipt", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			e := &Engine{cfg: Config{ReceiveDir: inbox, ReceiptDir: dir}}
			id := fmt.Sprintf("%032x", i)
			o := &offer{peer: "peer", localID: id, meta: message{ID: id}}
			p, err := e.stageReceipt(o, "", filepath.Join(inbox, id+".bin"))
			if err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(func() { e.finishReceipt(p, false) })
			if _, _, err := e.lookupReceipt("peer", "", id); err != ErrBusy {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > receiptLimit {
		t.Fatal(len(entries), err)
	}
	if err := pruneReceipts(dir, time.Now().Add(receiptTTL+time.Hour), false); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(dir)
	if err != nil || len(entries) != 40 {
		t.Fatal(len(entries), err)
	}
}

func TestReceiptReserveBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	e := &Engine{cfg: Config{ReceiveDir: t.TempDir(), ReceiptDir: dir}}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	o := &offer{peer: "peer", localID: id, meta: message{ID: id}}
	dst := filepath.Join(e.cfg.ReceiveDir, id+".bin")
	path, f, _, err := e.reserveReceipt(o, "", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { f.Close(); e.finishReceipt(path, false) }()
	if _, err := e.stageReceipt(o, "", dst); err != ErrBusy {
		t.Fatal("duplicate stage", err)
	}
	if _, _, err := e.lookupReceipt("peer", "", id); err != ErrBusy {
		t.Fatal("uncommitted lookup", err)
	}
	if err := pruneReceipts(dir, time.Now().Add(receiptTTL+time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".pending"); err != nil {
		t.Fatal(err)
	}
}

func TestDirectoryLockIsolation(t *testing.T) {
	var locks dirLocks
	first, second := t.TempDir(), t.TempDir()
	release := locks.lock(first)
	done := make(chan struct{})
	go func() { locks.lock(second)(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("unrelated journal blocked")
	}
	release()
	var wg sync.WaitGroup
	count := 0
	for range 100 {
		wg.Go(func() { defer locks.lock(first)(); count++ })
	}
	wg.Wait()
	if count != 100 || len(locks.dirs) != 0 {
		t.Fatal(count, len(locks.dirs))
	}
}

func TestReceiptCaseAlias(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Journal")
	alias := filepath.Join(root, "journal")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(alias); os.IsNotExist(err) {
		t.Skip("case-sensitive volume")
	} else if err != nil {
		t.Fatal(err)
	}
	e := &Engine{cfg: Config{ReceiveDir: t.TempDir(), ReceiptDir: dir}}
	other := &Engine{cfg: e.cfg}
	other.cfg.ReceiptDir = alias
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	o := &offer{peer: "peer", localID: id, meta: message{ID: id}}
	path, err := e.stageReceipt(o, "", filepath.Join(e.cfg.ReceiveDir, id+".bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer e.finishReceipt(path, false)
	if _, _, err := other.lookupReceipt(o.peer, o.pin, id); err != ErrBusy {
		t.Fatal("alias missed live stage", err)
	}
	if _, err := os.Stat(path + ".pending"); err != nil {
		t.Fatal(err)
	}
}
