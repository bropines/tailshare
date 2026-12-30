package core

import (
	"context"
	"errors"
	"testing"
)

func TestGovernorPressure(t *testing.T) {
	for name, total := range map[string]int64{"minimal": 8, "eco": 16, "balanced": 64, "performance": 256} {
		r, err := PresetBudget(name)
		if err != nil {
			t.Fatal(err)
		}
		s := r.Stats()
		flight, _ := r.cacheLimit()
		if s.BufferLimit+s.DriveRAMLimit+max(flight, maxExtent) > total<<20 {
			t.Fatal(name, s)
		}
		ctx := context.Background()
		b, err := r.buffer(ctx, ctx, chunkSize, false)
		if err != nil {
			t.Fatal(err)
		}
		r.SetPressure(MemoryCritical, true)
		r.put(b)
		if q := r.Stats(); q.BufferLimit != chunkSize || q.IdleBytes > 0 || q.StreamLimit != 1 || q.DriveRAMLimit != 0 {
			t.Fatal(q)
		}
		release, err := r.AdmitBackground(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err = r.AdmitBackground(cancelled); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		release()
		release()
		r.SetPressure(MemoryNormal, false)
		if r.Stats() != s {
			t.Fatal(name, r.Stats())
		}
	}
}
