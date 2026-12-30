package core

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func waitResources(t *testing.T, b *ResourceBudget, buffers, hashes int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s := b.Stats()
		if s.BufferWaiters == buffers && s.HashWaiters == hashes {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d buffer and %d hash waiters, got %+v", buffers, hashes, s)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestResourceLimits(t *testing.T) {
	for _, l := range []ResourceLimits{{BufferBytes: chunkSize - 1}, {MaxHashWorkers: -1}, {MaxHashWorkers: 33}, {Profile: 99}} {
		if _, err := NewResourceBudget(l); err == nil {
			t.Fatal("accepted", l)
		}
	}
	var zero ResourceBudget
	if s := zero.Stats(); s.BufferLimit != 4*chunkSize || s.HashLimit != 2 {
		t.Fatal(s)
	}
	b, err := NewResourceBudget(ResourceLimits{BufferBytes: 64 << 20, MaxHashWorkers: 6})
	if err != nil {
		t.Fatal(err)
	}
	if b.SetThermal(255) == nil || b.SetProfile(255) == nil {
		t.Fatal("invalid setting")
	}
	for _, tt := range []struct {
		p             PowerProfile
		level         ThermalLevel
		streams, hash int
		codec         bool
	}{
		{PowerAuto, ThermalNormal, 32, 6, true},
		{PowerBalanced, ThermalNormal, 4, 2, true},
		{PowerPerformance, ThermalWarm, 4, 2, true},
		{PowerPerformance, ThermalHot, 2, 1, false},
		{PowerPerformance, ThermalCritical, 1, 1, false},
		{PowerEco, ThermalNormal, 2, 1, false},
		{PowerPerformance, ThermalNormal, 32, 6, true},
	} {
		if b.SetProfile(tt.p) != nil || b.SetThermal(tt.level) != nil {
			t.Fatal(tt)
		}
		if s := b.Stats(); s.StreamLimit != tt.streams || s.HashLimit != tt.hash || b.compressionAllowed() != tt.codec || s.BufferLimit != min(64<<20, int64(tt.streams)*chunkSize) {
			t.Fatalf("%+v => %+v", tt, s)
		}
	}
}

func TestResourceHandoffAndCancellation(t *testing.T) {
	b, _ := NewResourceBudget(ResourceLimits{BufferBytes: chunkSize})
	defer b.Trim()
	bg := context.Background()
	first, err := b.buffer(bg, bg, chunkSize, false)
	if err != nil {
		t.Fatal(err)
	}
	first[10] = 42
	done := make(chan []byte, 1)
	ctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	go func() { buf, _ := b.buffer(ctx, bg, chunkSize, false); done <- buf }()
	waitResources(t, b, 1, 0)
	doomed, stop := context.WithCancel(ctx)
	defer stop()
	failed := make(chan error, 1)
	go func() { _, err := b.buffer(doomed, bg, 17, true); failed <- err }()
	waitResources(t, b, 2, 0)
	stop()
	if err := <-failed; err != context.Canceled {
		t.Fatal(err)
	}
	b.put(first)
	second := <-done
	if len(second) != len(first) || &second[0] != &first[0] || second[10] != 0 {
		t.Fatal("handoff must reuse and wipe")
	}
	b.put(second)
	if s := b.Stats(); s.BufferWaiters != 0 || s.BufferBytes != 0 || s.IdleBytes != chunkSize {
		t.Fatal(s)
	}
	b.Trim()
	if s := b.Stats(); s.IdleBytes != 0 {
		t.Fatal(s)
	}
}

func TestResourceCoolingAndEngineClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var b ResourceBudget
	defer b.Trim()
	if err := b.SetThermal(ThermalCritical); err != nil {
		t.Fatal(err)
	}
	first, err := b.buffer(ctx, ctx, chunkSize, false)
	if err != nil {
		t.Fatal(err)
	}
	defer b.put(first)
	if err = b.hash(ctx, ctx); err != nil {
		t.Fatal(err)
	}
	defer b.releaseHash()
	a, _ := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) { c.Resources = &b })
	finish := make(chan error, 2)
	go func() { _, err := a.fileHash(ctx, bytes.NewReader([]byte("abcd"))); finish <- err }()
	go func() {
		buf, err := b.buffer(ctx, ctx, chunkSize, false)
		if err == nil {
			b.put(buf)
		}
		finish <- err
	}()
	waitResources(t, &b, 1, 1)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-finish; err != ErrClosed {
		t.Fatal(err)
	}
	if err := b.SetThermal(ThermalNormal); err != nil {
		t.Fatal(err)
	}
	if err := <-finish; err != nil {
		t.Fatal(err)
	}
	waitResources(t, &b, 0, 0)
	if s := b.Stats(); s.BufferBytes != chunkSize || s.HashWorkers != 1 {
		t.Fatal(s)
	}
}

func TestResourceCompressedOutput(t *testing.T) {
	b, _ := NewResourceBudget(ResourceLimits{BufferBytes: chunkSize})
	defer b.Trim()
	raw := bytes.Repeat([]byte("xyz!"), int(chunkSize/4))
	try := func(want string) {
		t.Helper()
		in := bytes.NewReader(raw)
		coding, data, release, err := encodeBlock(in, int64(len(raw)), digest(raw), b)
		if release != nil {
			defer release()
		}
		if err != nil || coding != want {
			t.Fatal(coding, err)
		}
		if coding == "" {
			if in.Len() != len(raw) || release != nil {
				t.Fatal("raw fallback changed offset")
			}
		} else {
			if b.Stats().BufferBytes != chunkSize {
				t.Fatal("unaccounted output")
			}
			var out bytes.Buffer
			if _, err := inflateChunk(&out, bytes.NewReader(data), int64(len(data)), int64(len(raw))); err != nil || !bytes.Equal(out.Bytes(), raw) {
				t.Fatal(err)
			}
		}
	}
	try("deflate")
	held := b.tryEncode(chunkSize)
	if held == nil {
		t.Fatal("expected free capacity")
	}
	try("")
	b.put(held)
	b.SetThermal(ThermalHot)
	try("")
	b.SetThermal(ThermalNormal)
	// Compressible sample with high-entropy body. Abort before exceeding
	// the output reservation, then fall back to the entire raw source.
	rand.New(rand.NewSource(42)).Read(raw[sampleSize:])
	clear(raw[len(raw)/2-sampleSize : len(raw)/2+sampleSize])
	try("")
	if s := b.Stats(); s.BufferBytes != 0 || s.IdleBytes > chunkSize {
		t.Fatal(s)
	}
}

func TestResourceDuplexOneBlock(t *testing.T) {
	budget, _ := NewResourceBudget(ResourceLimits{BufferBytes: chunkSize, MaxHashWorkers: 1})
	defer budget.Trim()
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) { c.Resources = budget; c.Compression = true })
	raw := bytes.Repeat([]byte("abcd"), int(chunkSize/2+456))
	path := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for _, n := range []node{a, b} {
		go func() { done <- n.SendFile(ctx, "peer", path, "", "") }()
	}
	offerA, offerB := a.next(t, "offer"), b.next(t, "offer")
	if err := a.Accept(offerA.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.Accept(offerB.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []node{a, b} {
		ev := fileResult(t, n)
		if data, err := os.ReadFile(ev.Path); err != nil || !bytes.Equal(raw, data) {
			t.Fatal(ev, err)
		}
	}
	if s := budget.Stats(); s.BufferBytes != 0 || s.IdleBytes > chunkSize || s.HashWorkers != 0 || s.BufferWaiters+s.HashWaiters != 0 {
		t.Fatal(s)
	}
}

func BenchmarkResourceBuffer(b *testing.B) {
	var budget ResourceBudget
	defer budget.Trim()
	ctx := context.Background()
	first, _ := budget.buffer(ctx, ctx, chunkSize, false)
	budget.put(first)
	b.SetBytes(chunkSize)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		buf, err := budget.buffer(ctx, ctx, chunkSize, false)
		if err != nil {
			b.Fatal(err)
		}
		buf[0] = 42
		budget.put(buf)
	}
}

func BenchmarkResourceHash(b *testing.B) {
	for _, mode := range []string{"original", "shared"} {
		b.Run(mode, func(b *testing.B) {
			e := &Engine{ctx: context.Background()}
			if mode == "shared" {
				e.cfg.Resources = &ResourceBudget{}
			}
			data := bytes.NewReader(make([]byte, chunkSize*2))
			b.ReportAllocs()
			b.SetBytes(data.Size())
			b.ResetTimer()
			for range b.N {
				data.Seek(0, io.SeekStart)
				if _, err := e.fileHash(e.ctx, data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestResourceThermalGeometry(t *testing.T) {
	var budget ResourceBudget
	defer budget.Trim()
	budget.SetThermal(ThermalHot)
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		c.AdaptiveBlocks = true
		if i == 0 {
			c.Resources = &budget
			event := c.Event
			c.Event = func(ev Event) {
				if ev.Outgoing && ev.Type == "progress" {
					budget.SetThermal(ThermalCritical)
				}
				event(ev)
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	data := bytes.Repeat([]byte{7}, 8<<20)
	src := driveFixture(t, data)
	result := make(chan error, 1)
	go func() { result <- a.SendOpenFile(ctx, "peer", src, "hot.bin", "") }()
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	var ev Event
	for len(a.events) > 0 {
		ev = <-a.events
		if ev.BlockBytes != 1<<20 {
			t.Fatalf("geometry changed during transfer: %+v", ev)
		}
	}
	if ev.Done != int64(len(data)) || ev.Window != 1 {
		t.Fatal(ev)
	}
	if s := budget.Stats(); s.Uploads != 0 || s.UploadWaiters != 0 || s.BufferBytes != 0 || s.IdleBytes == 0 || s.IdleBytes > s.BufferLimit {
		t.Fatal(s)
	}
	budget.SetThermal(ThermalNormal)
	if a.dispatchLimit(true, 1<<20) != 16 || a.dispatchLimit(true, chunkSize) != 4 {
		t.Fatal("geometry not used for dispatch")
	}
}

func TestResourceTinyQueue(t *testing.T) {
	var budget ResourceBudget
	budget.SetThermal(ThermalCritical)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := budget.acquireUpload(ctx, ctx, false); err != nil {
		t.Fatal(err)
	}
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) { c.Resources = &budget })
	data := []byte("tiny")
	f := driveFixture(t, data)
	done := make(chan error, 1)
	go func() { done <- a.SendOpenFile(ctx, "peer", f, "tiny", "") }()
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	for budget.Stats().UploadWaiters != 1 {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	budget.releaseUpload()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s := budget.Stats(); s.Uploads != 0 || s.UploadWaiters != 0 || s.BufferBytes != 0 {
		t.Fatal(s)
	}
}
