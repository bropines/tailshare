package core

import (
	"bytes"
	"context"
	"net"
	"runtime"
	"testing"
	"time"
)

func TestAdaptiveSourceCapacity(t *testing.T) {
	c := newStreamController(32, []entry{{Total: 1 << 30}})
	// Four lanes complete one block per 10ms. The ordered reader already
	// needs 11ms per block, even though no single read dominates a PUT.
	for range 64 {
		c.observe(c.epoch, chunkSize, blockTiming{
			prepare: 11 * time.Millisecond, serial: 11 * time.Millisecond, exchange: 40 * time.Millisecond,
		})
	}
	if c.lanes != 4 {
		t.Fatalf("grew beyond source capacity: %+v", c)
	}
	ackWindow(&c, 40*time.Millisecond)
	if c.lanes != 8 {
		t.Fatal("did not probe after source recovered")
	}
	c.observe(c.epoch, chunkSize, blockTiming{queue: 7 * time.Second, exchange: time.Second})
	if c.lanes != 4 || c.hold != 3 {
		t.Fatal("queued work should undo probe without counting a path failure", c)
	}
}

func TestAdaptiveUnrepresentativeSamples(t *testing.T) {
	c := newStreamController(32, []entry{{Total: 1 << 30}})
	for _, sample := range []blockTiming{
		{reused: true}, {retries: 1}, {busy: 1}, {pace: time.Second}, {encoded: true},
		{encoded: true, payload: 1024}, {queue: 10 * time.Second},
	} {
		for range 8 {
			sample.exchange = 7 * time.Second
			c.observe(c.epoch, chunkSize, sample)
			sample.exchange = time.Millisecond
			c.observe(c.epoch, chunkSize, sample)
		}
	}
	if c.lanes != 4 || c.count != 0 || c.epoch != 0 {
		t.Fatal("unrepresentative samples changed controller", c)
	}
}

func TestAdaptiveThermalDrainAndRecover(t *testing.T) {
	var windows streamWindows
	f := windows.join("peer", 7, []entry{{Total: chunkSize}})
	defer f.leave()
	for range 4 {
		if _, wait := f.reserveCapped(32); wait != nil {
			t.Fatal("initial window blocked")
		}
	}
	_, ready := f.reserveCapped(1)
	if ready == nil {
		t.Fatal("no drain")
	}
	for i := range 4 {
		f.complete(0, chunkSize, blockTiming{exchange: time.Millisecond}, true)
		select {
		case <-ready:
			if i != 3 {
				t.Fatal("premature wake")
			}
		default:
			if i == 3 {
				t.Fatal("lost wake")
			}
		}
	}
	for range 64 {
		epoch, wait := f.reserveCapped(32)
		if wait != nil {
			t.Fatal("remained blocked after cooling")
		}
		f.complete(epoch, chunkSize, blockTiming{exchange: time.Millisecond}, true)
	}
	if f.w.lanes != 7 {
		t.Fatal("did not respect negotiated maximum after recovery", f.w.lanes)
	}
}

func TestTransferDiagnostics(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var budget ResourceBudget
		if err := budget.SetThermal(ThermalCritical); err != nil {
			t.Fatal(err)
		}
		a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
			if i == 0 {
				c.Diagnostics = enabled
				c.Resources = &budget
			}
		})
		src := hashFixture(t, bytes.Repeat([]byte{7}, int(chunkSize)+512*1024))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- a.SendOpenFile(ctx, "peer", src.file, "sample.bin", "") }()
		if err := b.Accept(b.next(t, "offer").ID); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		first := a.next(t, "progress")
		final := a.next(t, "progress")
		if final.Window != 1 || final.Done != final.Total {
			t.Fatal(final)
		}
		if !enabled {
			if first.Diagnostics != nil || final.Diagnostics != nil {
				t.Fatal("diagnostics enabled by default")
			}
			continue
		}
		// On Windows both cached file reads can complete within a clock tick.
		// The exact contribution is checked with fixed samples below.
		d := final.Diagnostics
		if first.Diagnostics == nil || first.Diagnostics.Blocks != 1 || d == nil || d.Blocks != 2 ||
			d.Elapsed <= 0 || d.Hash <= 0 || d.Read < 0 || (runtime.GOOS != "windows" && d.Read == 0) || d.WindowWait <= 0 ||
			d.Write <= 0 || d.Response <= 0 || d.Pacing != 0 || d.DominantStage() == "" {
			t.Fatalf("first=%+v final=%+v", first.Diagnostics, d)
		}
	}
}

// A one-byte in-memory PUT can complete in a single clock tick on
// Windows. Model a measurable write and response rather than depending
// on scheduler jitter to separate those samples.
type delayedDiagnosticConn struct{ net.Conn }

func (c delayedDiagnosticConn) Write(b []byte) (int, error) {
	time.Sleep(4 * time.Millisecond)
	return c.Conn.Write(b)
}
func (c delayedDiagnosticConn) Read(b []byte) (int, error) {
	time.Sleep(4 * time.Millisecond)
	return c.Conn.Read(b)
}

func TestTransferDiagnosticsBusy(t *testing.T) {
	a, p, _ := scriptedBlockPeer(t, true)
	a.cfg.Diagnostics = true
	dial := a.cfg.Dial
	a.cfg.Dial = func(ctx context.Context, peer string) (net.Conn, error) {
		c, err := dial(ctx, peer)
		if err != nil {
			return nil, err
		}
		return delayedDiagnosticConn{c}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, chunkPoolKey{}, p)
	timing, err := a.uploadBlock(ctx, p.peer, p.id, block{n: 1}, source{inline: "a", inlineHash: digest([]byte("a"))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var d TransferDiagnostics
	d.record(timing)
	if d.BusyReplies != 1 || d.RetryCost < 250*time.Millisecond || timing.retries != 0 || d.Write <= 0 || d.Response <= 0 {
		t.Fatal(d)
	}
}

func TestTransferDiagnosticsNoDoubleCounting(t *testing.T) {
	var d TransferDiagnostics
	d.record(blockTiming{
		prepare: 6 * time.Second, serial: 5 * time.Second, read: 3 * time.Second, hash: 2 * time.Second,
		exchange: 11 * time.Second, local: 6 * time.Second, encode: 2 * time.Second,
		pace: 4 * time.Second, write: 6 * time.Second, ack: 2 * time.Second,
	})
	if d.Read != 3*time.Second || d.Prepare != time.Second || d.Setup != time.Second || d.Write != 2*time.Second || d.DominantStage() != "pacing" {
		t.Fatal(d)
	}
}

func BenchmarkAdaptiveDiagnostics(b *testing.B) {
	var d TransferDiagnostics
	c := newStreamController(32, []entry{{Total: 1 << 30}})
	sample := blockTiming{serial: time.Millisecond, prepare: time.Millisecond, read: time.Millisecond,
		exchange: 40 * time.Millisecond, write: 30 * time.Millisecond, ack: 8 * time.Millisecond, payload: chunkSize}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c.observe(c.epoch, chunkSize, sample)
		d.record(sample)
	}
	if d.Blocks != b.N {
		b.Fatal(d)
	}
}

func TestAdaptiveSlowPathRecovers(t *testing.T) {
	for _, latency := range []time.Duration{3 * time.Second, 6 * time.Second} {
		c := newStreamController(8, []entry{{Total: 10 << 30}})
		for range 64 {
			ackWindow(&c, latency)
		}
		if c.lanes != 8 {
			t.Fatalf("independent slow path %s stuck at %d", latency, c.lanes)
		}
	}
	shared := newStreamController(32, []entry{{Total: 10 << 30}})
	for range 100 {
		ackWindow(&shared, time.Duration(shared.lanes)*6*time.Second)
		if shared.lanes > 2 {
			t.Fatal("shared bottleneck overshot", shared)
		}
	}
}

func TestAdaptiveResumesAfterLocalStallAndBusy(t *testing.T) {
	c := newStreamController(16, []entry{{Total: chunkSize}})
	for range 50 {
		c.observe(c.epoch, chunkSize, blockTiming{exchange: 10 * time.Second, busy: 3})
		c.observe(c.epoch, chunkSize, blockTiming{exchange: time.Second, prepare: 15 * time.Second})
	}
	if c.lanes != 4 {
		t.Fatal(c)
	}
	for range 100 {
		c.observe(c.epoch, chunkSize, blockTiming{exchange: 100 * time.Millisecond, payload: chunkSize})
	}
	if c.lanes != 16 {
		t.Fatal("window stuck after busy replies or stalled source", c)
	}
}

func TestAdaptiveBufferCeiling(t *testing.T) {
	b, err := NewResourceBudget(ResourceLimits{BufferBytes: 2 * chunkSize, Profile: PowerPerformance})
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{cfg: Config{Resources: b}}
	if e.dispatchLimit(true, chunkSize) != 2 || e.dispatchLimit(false, chunkSize) != StreamLimit {
		t.Fatal(b.Stats())
	}
	if err := b.SetThermal(ThermalCritical); err != nil {
		t.Fatal(err)
	}
	if e.dispatchLimit(true, chunkSize) != 1 || e.dispatchLimit(false, chunkSize) != 1 {
		t.Fatal(b.Stats())
	}
}

func TestAdaptiveMinimumUnit(t *testing.T) {
	c := newStreamController(8, []entry{{Total: chunkSize}})
	for range 4 {
		c.observe(c.epoch, smallFile, blockTiming{payload: smallFile, exchange: time.Millisecond})
	}
	if c.lanes != 4 {
		t.Fatal("trained on a tail block")
	}
	for range 4 {
		c.observe(c.epoch, smallFile, blockTiming{payload: smallFile, exchange: time.Millisecond, minimumUnit: true})
	}
	if c.lanes != 8 {
		t.Fatal("stalled on a resumed 256 KiB geometry")
	}
}
