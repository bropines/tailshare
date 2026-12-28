package core

import (
	"testing"
	"time"
)

// Simulate one window: each stream has the same service time, and all
// streams run concurrently, sharing a bottleneck if the test models one.
func ackWindow(c *streamController, elapsed time.Duration) {
	epoch := c.epoch
	for range c.lanes {
		c.ack(epoch, chunkSize, elapsed)
	}
}

func TestAdaptiveBulk(t *testing.T) {
	bulk := []entry{{Total: 10 << 30}}
	for _, tc := range []struct {
		name    string
		latency func(int) time.Duration
		want    []int
	}{
		{"independent", func(int) time.Duration { return 100 * time.Millisecond }, []int{8, 16, 32, 32, 32}},
		{"shared bottleneck", func(n int) time.Duration { return time.Duration(n) * 125 * time.Millisecond }, []int{8, 4, 4, 4, 4}},
		{"scales until eight", func(n int) time.Duration { return time.Duration(max(8, n)) * 30 * time.Millisecond }, []int{8, 16, 8, 8, 8}},
		{"high latency", func(int) time.Duration { return 3 * time.Second }, []int{4, 4, 4, 4}},
		{"stall", func(int) time.Duration { return 6 * time.Second }, []int{2, 1, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newStreamController(32, bulk)
			if c.lanes != 4 {
				t.Fatalf("started at %d", c.lanes)
			}
			for i, want := range tc.want {
				ackWindow(&c, tc.latency(c.lanes))
				if c.lanes != want {
					t.Fatalf("window %d: got %d, want %d", i, c.lanes, want)
				}
			}
		})
	}
}

func TestAdaptiveLimits(t *testing.T) {
	for limit := 1; limit <= StreamLimit; limit++ {
		c := newStreamController(limit, []entry{{Total: 1 << 30}})
		for range 8 {
			if c.lanes < 1 || c.lanes > limit {
				t.Fatalf("limit %d: %d", limit, c.lanes)
			}
			ackWindow(&c, 10*time.Millisecond)
		}
		if c.lanes != limit {
			t.Fatalf("could not reach %d: %d", limit, c.lanes)
		}
	}
}

func TestAdaptiveRecovery(t *testing.T) {
	c := newStreamController(32, []entry{{Total: 1 << 30}})
	for range 4 {
		ackWindow(&c, 100*time.Millisecond)
	}
	// A sudden drop in throughput at the same concurrency is a signal
	// even without a transport error or a five-second timeout.
	ackWindow(&c, 300*time.Millisecond)
	if c.lanes != 16 {
		t.Fatal(c)
	}
	epoch := c.epoch
	for range 16 {
		c.failure(epoch)
		c.ack(epoch, chunkSize, time.Millisecond)
	}
	if c.lanes != 8 {
		t.Fatalf("one outage caused multiple cuts: %+v", c)
	}
	for range 4 {
		ackWindow(&c, 100*time.Millisecond)
	}
	if c.lanes != 8 {
		t.Fatal(c)
	}
	for range 3 {
		ackWindow(&c, 100*time.Millisecond)
	}
	if c.lanes != 32 {
		t.Fatalf("did not recover: %+v", c)
	}
}

func TestAdaptiveTinyAndMixed(t *testing.T) {
	tiny := newStreamController(32, []entry{{Total: 5}})
	mixed := newStreamController(32, []entry{{Total: 5}, {Total: chunkSize}})
	for range 28 {
		tiny.ack(tiny.epoch, 5, time.Millisecond)
		mixed.ack(mixed.epoch, 5, time.Millisecond)
	}
	if tiny.lanes != 32 || mixed.lanes != 4 {
		t.Fatal(tiny, mixed)
	}
	ackWindow(&mixed, 80*time.Millisecond)
	if mixed.lanes != 8 {
		t.Fatal(mixed)
	}
}

func TestObserveExcludesSourceAndPacing(t *testing.T) {
	c := newStreamController(32, []entry{{Total: 10 << 30}})
	for range 32 {
		c.observe(c.epoch, chunkSize, blockTiming{prepare: 7 * time.Second, exchange: time.Second})
		c.observe(c.epoch, chunkSize, blockTiming{local: 6 * time.Second, exchange: 7 * time.Second})
	}
	if c.lanes != 4 || c.count != 0 {
		t.Fatal(c)
	}
	c.observe(c.epoch, chunkSize, blockTiming{exchange: 6 * time.Second})
	if c.lanes != 2 {
		t.Fatal(c)
	}
}
