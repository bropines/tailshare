package core

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

// PowerProfile limits expensive optional work. No profile overrides MaxStreams,
// LowPower, a memory limit or a thermal hint.
type PowerProfile uint8

const (
	PowerAuto PowerProfile = iota // let the adaptive window grow when cool
	PowerPerformance
	PowerBalanced
	PowerEco
)

// ThermalLevel is supplied by the host. The SDK never polls device sensors.
type ThermalLevel uint8

const (
	ThermalNormal ThermalLevel = iota
	ThermalWarm
	ThermalHot
	ThermalCritical
)

type ResourceLimits struct {
	// BufferBytes covers live fast-file payloads, optional encoded output
	// and their idle pool. Minimum 4 MiB. Zero selects 16 MiB.
	BufferBytes int64
	// MaxHashWorkers bounds local file hashing. Zero selects two.
	MaxHashWorkers int
	// DriveRAMBytes optionally caps the sum of retained Drive extents.
	// Zero leaves the per-reader limits unchanged.
	DriveRAMBytes int64
	Profile       PowerProfile
}

// ResourceStats is a snapshot of the shared budget. Lower limits drain
// existing work without interrupting an active block.
type ResourceStats struct {
	Pressure                                MemoryPressure
	BatterySaver                            bool
	FileLimit, OpenFiles, FileWaiters       int
	Profile                                 PowerProfile
	Thermal                                 ThermalLevel
	StreamLimit, HashLimit                  int
	BufferLimit, BufferBytes, IdleBytes     int64
	DriveRAMLimit, DriveRAMBytes            int64
	HashWorkers, BufferWaiters, HashWaiters int
	Uploads, UploadWaiters                  int
}

// ResourceBudget coordinates file work across engines. Its zero value is
// ready for use. Share by pointer and do not copy after first use.
type ResourceBudget struct {
	pressure                       MemoryPressure
	managed, minimal, batterySaver bool
	files                          resourceGate
	driveFlight                    cacheGate // shared in-flight SmartReader bytes
	mu                             sync.Mutex
	limits                         ResourceLimits
	thermal                        ThermalLevel
	data, hashes, uploads          resourceGate
	idle                           [][]byte
	idleBytes                      int64
	timer                          *time.Timer
	idleUntil                      time.Time
	driveOrder                     list.List
	driveUsed                      int64
}

// NewResourceBudget allocates no payloads and starts no background workers.
func NewResourceBudget(l ResourceLimits) (*ResourceBudget, error) {
	if l.DriveRAMBytes < 0 || l.Profile > PowerEco || l.MaxHashWorkers < 0 || l.MaxHashWorkers > StreamLimit ||
		(l.BufferBytes != 0 && l.BufferBytes < chunkSize) {
		return nil, errors.New("invalid TailShare resource limits")
	}
	return &ResourceBudget{limits: l}, nil
}

// SetProfile changes policy for future work, including the next block.
func (r *ResourceBudget) SetProfile(p PowerProfile) error {
	if p > PowerEco {
		return errors.New("invalid power profile")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limits.Profile = p
	r.updateLocked()
	return nil
}

// SetThermal imposes a ceiling even in performance mode.
func (r *ResourceBudget) SetThermal(t ThermalLevel) error {
	if t > ThermalCritical {
		return errors.New("invalid thermal level")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.thermal = t
	r.updateLocked()
	return nil
}

func (r *ResourceBudget) statsLocked() ResourceStats {
	s := ResourceStats{Profile: r.limits.Profile, Thermal: r.thermal,
		DriveRAMBytes: r.driveUsed, DriveRAMLimit: r.limits.DriveRAMBytes,
		BufferBytes: r.data.used, IdleBytes: r.idleBytes,
		Uploads: int(r.uploads.used), UploadWaiters: r.uploads.waiting(),
		HashWorkers: int(r.hashes.used), BufferWaiters: r.data.waiting(), HashWaiters: r.hashes.waiting(),
		BufferLimit: r.limits.BufferBytes, HashLimit: r.limits.MaxHashWorkers, StreamLimit: StreamLimit}
	if s.BufferLimit == 0 {
		s.BufferLimit = 4 * chunkSize
	}
	if s.HashLimit == 0 {
		s.HashLimit = 2
	}
	if s.Profile == PowerBalanced || s.Thermal >= ThermalWarm {
		s.StreamLimit = 4
		s.HashLimit = min(s.HashLimit, 2)
	}
	if s.Profile == PowerEco || s.Thermal >= ThermalHot {
		s.StreamLimit = 2
		s.HashLimit = 1
		s.DriveRAMLimit = min(s.DriveRAMLimit, chunkSize)
	}
	if s.Thermal == ThermalCritical {
		s.StreamLimit = 1
		s.DriveRAMLimit = 0
	}
	s.BufferLimit = min(s.BufferLimit, int64(s.StreamLimit)*chunkSize)
	s.Pressure, s.BatterySaver = r.pressure, r.batterySaver
	if r.batterySaver || r.pressure >= MemoryLow {
		s.BufferLimit = min(s.BufferLimit, 2*chunkSize)
		s.DriveRAMLimit = min(s.DriveRAMLimit, chunkSize)
		s.StreamLimit = min(s.StreamLimit, 2)
		s.HashLimit = 1
	}
	if r.pressure == MemoryCritical || r.minimal {
		s.BufferLimit = chunkSize
		s.DriveRAMLimit = 0
		s.StreamLimit, s.HashLimit = 1, 1
	}
	s.FileLimit = min(8, s.StreamLimit)
	s.OpenFiles, s.FileWaiters = int(r.files.used), r.files.waiting()
	return s
}

// Stats reports payload bytes rather than total process memory.
func (r *ResourceBudget) Stats() ResourceStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statsLocked()
}

func (r *ResourceBudget) streamLimit() int {
	if r == nil {
		return StreamLimit
	}
	return r.Stats().StreamLimit
}
func (r *ResourceBudget) compressionAllowed() bool { return r.streamLimit() > 2 }

// Trim releases idle payloads and shared RAM cache entries. It never
// deletes a disk cache or interrupts active reads.
func (r *ResourceBudget) Trim() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trimBuffersLocked()
	r.trimDriveLocked(0)
}

func (r *ResourceBudget) trimBuffersLocked() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.idle = nil
	r.idleBytes = 0
}

type resourceGate struct {
	used         int64
	small, large list.List
	burst        int
}
type resourceWait struct {
	need   int64
	ready  chan struct{}
	buffer []byte
}

func (g *resourceGate) waiting() int { return g.small.Len() + g.large.Len() }

// Assign the idle buffer to the waiter while still under the lock. Dropping
// it before waking the waiter would defeat pooling under steady contention.
func (r *ResourceBudget) takeLocked(g *resourceGate, n int64) []byte {
	g.used += n
	if g != &r.data {
		return nil
	}
	for i := len(r.idle) - 1; i >= 0; i-- {
		if int64(len(r.idle[i])) == n {
			return r.popLocked(i)
		}
	}
	return nil
}

// Keep FIFO within each class and leave room for a large request after
// three small grants. A hash reservation is one worker, a payload uses bytes.
func (r *ResourceBudget) grant(g *resourceGate, limit int64) {
	for g.waiting() > 0 {
		q := &g.large
		if g.small.Len() > 0 && (g.large.Len() == 0 || g.burst < smallBurst) {
			q = &g.small
		}
		w := q.Front().Value.(*resourceWait)
		if g.used+w.need > limit {
			return
		}
		if q == &g.small && g.large.Len() > 0 {
			g.burst++
		} else {
			g.burst = 0
		}
		w.buffer = r.takeLocked(g, w.need)
		q.Remove(q.Front())
		close(w.ready)
	}
}

func (r *ResourceBudget) updateLocked() {
	s := r.statsLocked()
	r.trimDriveLocked(s.DriveRAMLimit)
	r.grant(&r.hashes, int64(s.HashLimit))
	r.grant(&r.files, int64(s.FileLimit))
	r.grant(&r.uploads, int64(s.StreamLimit))
	r.grant(&r.data, s.BufferLimit)
	for len(r.idle) > 0 && r.data.used+r.idleBytes > s.BufferLimit {
		r.popLocked(0)
	}
}

func (r *ResourceBudget) acquire(ctx, engine context.Context, g *resourceGate, n int64, small bool) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if engine.Err() != nil {
		return nil, ErrClosed
	}
	r.mu.Lock()
	s := r.statsLocked()
	limit := s.BufferLimit
	switch g {
	case &r.hashes:
		limit = int64(s.HashLimit)
	case &r.files:
		limit = int64(s.FileLimit)
	case &r.uploads:
		limit = int64(s.StreamLimit)
	}
	if g.waiting() == 0 && g.used+n <= limit {
		b := r.takeLocked(g, n)
		r.updateLocked()
		r.mu.Unlock()
		return b, nil
	}
	q := &g.large
	if small {
		q = &g.small
	}
	w := &resourceWait{need: n, ready: make(chan struct{})}
	entry := q.PushBack(w)
	r.updateLocked()
	r.mu.Unlock()
	select {
	case <-w.ready:
		if ctx.Err() == nil && engine.Err() == nil {
			return w.buffer, nil
		}
	case <-ctx.Done():
	case <-engine.Done():
	}
	r.mu.Lock()
	select {
	case <-w.ready:
		g.used -= n
	default:
		q.Remove(entry)
	}
	r.updateLocked()
	r.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, ErrClosed
}

func (r *ResourceBudget) hash(ctx, engine context.Context) error {
	_, err := r.acquire(ctx, engine, &r.hashes, 1, false)
	return err
}
func (r *ResourceBudget) releaseHash() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hashes.used--
	r.grant(&r.hashes, int64(r.statsLocked().HashLimit))
}

func (r *ResourceBudget) acquireUpload(ctx, engine context.Context, small bool) error {
	_, err := r.acquire(ctx, engine, &r.uploads, 1, small)
	return err
}
func (r *ResourceBudget) releaseUpload() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uploads.used--
	r.grant(&r.uploads, int64(r.statsLocked().StreamLimit))
}

func (r *ResourceBudget) popLocked(i int) []byte {
	n := len(r.idle) - 1
	b := r.idle[i]
	r.idle[i] = r.idle[n]
	r.idle[n] = nil
	r.idle = r.idle[:n]
	r.idleBytes -= int64(len(b))
	return b
}

// Optional compression must never wait for memory held by its own source.
func (r *ResourceBudget) tryEncode(n int64) []byte {
	r.mu.Lock()
	s := r.statsLocked()
	if s.StreamLimit <= 2 || r.data.waiting() != 0 || n+r.data.used > s.BufferLimit {
		r.mu.Unlock()
		return nil
	}
	b := r.takeLocked(&r.data, n)
	r.updateLocked()
	r.mu.Unlock()
	if b == nil {
		b = make([]byte, n)
	}
	return b
}

func (r *ResourceBudget) buffer(ctx, engine context.Context, n int64, small bool) ([]byte, error) {
	b, err := r.acquire(ctx, engine, &r.data, n, small)
	if err == nil && b == nil {
		b = make([]byte, n)
	}
	return b, err
}

func (r *ResourceBudget) put(b []byte) {
	clear(b)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data.used -= int64(len(b))
	if n := len(b); r.pressure == MemoryNormal && n >= 256<<10 && n <= int(chunkSize) && n&(n-1) == 0 {
		r.idleBytes += int64(n)
		r.idle = append(r.idle, b)
		const keep = 10 * time.Second
		r.idleUntil = time.Now().Add(keep)
		if r.timer == nil {
			r.timer = time.AfterFunc(keep, r.expireBuffers)
		}
	}
	r.updateLocked()
}

// A callback may already be waiting for mu when a buffer is returned.
// Check the newest deadline while holding the same lock as put.
func (r *ResourceBudget) expireBuffers() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.timer == nil {
		return
	}
	if left := time.Until(r.idleUntil); left > 0 {
		r.timer.Reset(left)
		return
	}
	r.trimBuffersLocked()
}
