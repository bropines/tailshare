package core

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"
)

func TestAdaptiveBlockResume(t *testing.T) {
	for _, saved := range []int64{0, 512 << 10} {
		a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) { c.AdaptiveBlocks = true; c.LowPower = true })
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		data := bytes.Repeat([]byte{9}, 3<<20+64)
		f := driveFixture(t, data)
		result := make(chan error, 1)
		go func() { result <- a.SendOpenFile(ctx, "peer", f, "x", "") }()
		offer := b.next(t, "offer")
		unit := int64(1 << 20)
		if saved != 0 {
			unit = saved
			b.mu.Lock()
			var path string
			for _, o := range b.pending {
				path = b.piecePath(o)
			}
			b.mu.Unlock()
			if err := os.WriteFile(path, data[:saved], 0600); err != nil {
				t.Fatal(err)
			}
			p := pieceMap{Partial: Partial{pieceKey(path), "x", "file", saved, int64(len(data))}, BlockSize: saved, Bits: []byte{1}}
			if err := p.save(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Accept(offer.ID); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		var ev Event
		for len(a.events) > 0 {
			ev = <-a.events
		}
		if ev.BlockBytes != unit || ev.Done != int64(len(data)) || ev.ReusedBytes != saved {
			t.Fatal(ev)
		}
	}
	if validBlockSize(256<<10, 1<<40) || validBlockSize(300<<10, 1<<20) {
		t.Fatal("unbounded")
	}
}

func TestCoarseCandidates(t *testing.T) {
	for unit := int64(256 << 10); unit <= chunkSize; unit *= 2 {
		for _, total := range []int64{1, chunkSize - 1, chunkSize, chunkSize + 1, 19*chunkSize + 200} {
			p := pieceMap{BlockSize: unit, Partial: Partial{Total: total}}
			n := (total + unit - 1) / unit
			p.Bits = bytes.Repeat([]byte{0xff}, int((n+7)/8))
			nLarge := int((total + chunkSize - 1) / chunkSize)
			for missing := -1; missing < int(n); missing++ {
				if missing >= 0 {
					p.Bits[missing/8] &^= 1 << uint(missing%8)
				}
				coarse := pieceMap{Bits: coarseCandidates(p)}
				for i := range nLarge + 1 {
					want := i < nLarge && (missing < 0 || i != missing/int(chunkSize/unit))
					if coarse.has(i) != want {
						t.Fatalf("unit=%d total=%d missing=%d i=%d bits=%08b", unit, total, missing, i, coarse.Bits)
					}
				}
				if missing >= 0 {
					p.mark(missing)
				}
			}
			p.Bits = p.Bits[:len(p.Bits)-1]
			if coarseCandidates(p) != nil {
				t.Fatal("short bitmap accepted")
			}
		}
	}
}

// No TailShare-Block request header, equivalent to a pre-negotiation fast sender.
func TestLegacySenderResumesAdaptivePartial(t *testing.T) {
	const unit = int64(1 << 20)
	for _, corrupt := range []bool{false, true} {
		a, b := pair(t, 0, -1)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		data := bytes.Repeat([]byte{0x9b}, 2*int(chunkSize)+1537)
		f := driveFixture(t, data)
		done := make(chan error, 1)
		go func() { done <- a.SendOpenFile(ctx, "peer", f, "x", "") }()
		offer := b.next(t, "offer")
		b.mu.Lock()
		var path string
		for _, o := range b.pending {
			path = b.piecePath(o)
		}
		b.mu.Unlock()
		if corrupt {
			data[0] ^= 1
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		// 4 complete sub-blocks, 3 of 4 sub-blocks, then a short tail.
		p := pieceMap{Partial: Partial{pieceKey(path), "x", "file", 7*unit + 1537, int64(len(data))}, BlockSize: unit, Bits: []byte{0x7f, 1}}
		if err := p.save(path); err != nil {
			t.Fatal(err)
		}
		if err := b.Accept(offer.ID); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		var ev Event
		for len(a.events) > 0 {
			ev = <-a.events
		}
		want := chunkSize + 1537
		if corrupt {
			want = 1537
		}
		if ev.BlockBytes != chunkSize || ev.ReusedBytes != want || ev.PayloadBytes != ev.Total-want {
			t.Fatal(ev)
		}
	}
}
