package core

import (
	"context"
	"io"
	"math/rand"
	"sync"
	"testing"
)

func TestBudgetDriveLRU(t *testing.T) {
	ctx := context.Background()
	budget, err := NewResourceBudget(ResourceLimits{DriveRAMBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	a := cacheDriveBudget(t, []byte("same"), nil, budget, false)
	b := cacheDriveBudget(t, []byte("same"), nil, budget, false)
	c := cacheDriveBudget(t, []byte("cold"), nil, budget, false)
	x := cacheReader(t, a, CacheConfig{RAMBytes: 4})
	y := cacheReader(t, b, CacheConfig{RAMBytes: 4})
	z := c.CachedReader()
	read := func(r interface {
		ReadAtContext(context.Context, []byte, int64) (int, error)
	}, want string) {
		t.Helper()
		var buf [4]byte
		if n, err := r.ReadAtContext(ctx, buf[:], 0); n != len(buf) || err != nil || string(buf[:]) != want {
			t.Fatal(n, err, buf)
		}
		if s := budget.Stats(); s.DriveRAMBytes > s.DriveRAMLimit {
			t.Fatal(s)
		}
	}
	read(x, "same")
	read(y, "same")
	if a.next.Load() != 1 || b.next.Load() != 1 || budget.Stats().DriveRAMBytes != 8 {
		t.Fatal("readers shared content")
	}
	read(x, "same")
	read(z, "cold")
	read(x, "same")
	read(y, "same")
	if a.next.Load() != 1 || b.next.Load() != 2 {
		t.Fatal("wrong LRU", a.next.Load(), b.next.Load())
	}
	if err := x.Clear(); err != nil {
		t.Fatal(err)
	}
	if s := budget.Stats(); s.DriveRAMBytes != 4 {
		t.Fatal(s)
	}
	y.Close()
	if s := budget.Stats(); s.DriveRAMBytes != 0 {
		t.Fatal(s)
	}
	read(z, "cold")
	budget.Trim()
	read(z, "cold")
	if c.next.Load() != 3 {
		t.Fatal(c.next.Load())
	}
	budget.SetThermal(ThermalCritical)
	read(z, "cold")
	if s := budget.Stats(); s.DriveRAMBytes != 0 {
		t.Fatal(s)
	}
}

func TestBudgetDriveOffline(t *testing.T) {
	ctx := context.Background()
	budget, _ := NewResourceBudget(ResourceLimits{DriveRAMBytes: 8})
	r := cacheDriveBudget(t, []byte("data"), nil, budget, false)
	cfg := CacheConfig{RAMBytes: 8, DiskBytes: 8, Dir: t.TempDir()}
	c := cacheReader(t, r, cfg)
	if err := c.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if s := budget.Stats(); s.DriveRAMBytes != 0 {
		t.Fatal(s)
	}
	offline, err := budget.OpenPinnedDrive(ctx, r.id, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer offline.Close()
	if err := offline.WriteRange(ctx, io.Discard, 0, 4); err != nil {
		t.Fatal(err)
	}
	if s := budget.Stats(); s.DriveRAMBytes != 4 {
		t.Fatal(s)
	}
	budget.Trim()
	if err := offline.WriteRange(ctx, io.Discard, 0, 4); err != nil {
		t.Fatal(err)
	}
	if s := budget.Stats(); s.DriveRAMBytes != 4 {
		t.Fatal(s)
	}
}

func TestBudgetDrivePrefetch(t *testing.T) {
	data := make([]byte, 10<<20)
	rand.New(rand.NewSource(42)).Read(data)
	var budget ResourceBudget
	cfg := CacheConfig{RAMBytes: 2 * maxExtent, Prefetch: true}
	for _, eco := range []bool{false, true} {
		r := cacheDriveBudget(t, data, nil, &budget, eco)
		c := cacheReader(t, r, cfg)
		for _, tc := range []struct {
			p       PowerProfile
			thermal ThermalLevel
			want    uint64
		}{{PowerEco, ThermalNormal, 2}, {PowerPerformance, ThermalWarm, 2}, {PowerAuto, ThermalNormal, 3}} {
			if err := c.Clear(); err != nil {
				t.Fatal(err)
			}
			budget.SetProfile(tc.p)
			budget.SetThermal(tc.thermal)
			before := r.next.Load()
			if err := c.WriteRange(context.Background(), io.Discard, 0, r.parts[1].start+1); err != nil {
				t.Fatal(err)
			}
			c.wg.Wait()
			if eco {
				tc.want = 2
			}
			if n := r.next.Load() - before; n != tc.want {
				t.Fatal(n, tc, eco)
			}
		}
	}
}

func TestBudgetDriveConcurrent(t *testing.T) {
	budget, _ := NewResourceBudget(ResourceLimits{DriveRAMBytes: 32})
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tier := newRAM(16, budget)
			for j := range 300 {
				k := cacheKey{size: 8}
				k.hash[0] = byte(i)
				k.hash[1] = byte(j)
				tier.retain(k, make([]byte, 8))
				tier.lookup(k)
				if i == 0 && j%20 == 0 {
					budget.Trim()
				}
				if i == 1 && j%10 == 0 {
					budget.SetThermal(ThermalLevel(j / 10 % 4))
				}
				if s := budget.Stats(); s.DriveRAMBytes > s.DriveRAMLimit || s.DriveRAMBytes < 0 {
					t.Error(s)
				}
			}
			tier.clear()
		}()
	}
	wg.Wait()
	if budget.Stats().DriveRAMBytes != 0 || budget.driveOrder.Len() != 0 {
		t.Fatal("retained entries")
	}
}
