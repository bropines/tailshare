package core

import (
	"context"
	"sync"
)

// MemoryPressure is an OS hint, independent of thermal and battery policy.
type MemoryPressure uint8

const (
	MemoryNormal MemoryPressure = iota
	MemoryLow
	MemoryCritical
)

// PresetBudget creates a shared budget for file payloads, retained Drive data
// and in-flight Drive reads. The total is not an RSS limit. No OS polling.
func PresetBudget(name string) (*ResourceBudget, error) {
	var l ResourceLimits
	switch name {
	case "minimal":
		l = ResourceLimits{BufferBytes: 4 << 20, DriveRAMBytes: 4 << 20, MaxHashWorkers: 1, Profile: PowerEco}
	case "eco":
		l = ResourceLimits{BufferBytes: 8 << 20, DriveRAMBytes: 4 << 20, MaxHashWorkers: 1, Profile: PowerEco}
	case "balanced":
		l = ResourceLimits{BufferBytes: 16 << 20, DriveRAMBytes: 32 << 20, MaxHashWorkers: 2, Profile: PowerBalanced}
	case "performance":
		l = ResourceLimits{BufferBytes: 128 << 20, DriveRAMBytes: 64 << 20, MaxHashWorkers: 4, Profile: PowerPerformance}
	default:
		return nil, ErrProtocol
	}
	r, err := NewResourceBudget(l)
	if err == nil {
		r.managed = true
		r.minimal = name == "minimal"
	}
	return r, err
}

// SetPressure drops idle buffers immediately. The host can recover in steps
// (Critical → Low → Normal) without a background polling goroutine.
func (r *ResourceBudget) SetPressure(level MemoryPressure, batterySaver bool) error {
	if level > MemoryCritical {
		return ErrProtocol
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pressure = level
	r.batterySaver = batterySaver
	if level != MemoryNormal {
		r.trimBuffersLocked()
	}
	r.updateLocked()
	return nil
}

// AdmitBackground lets host maintenance work participate in the same file
// admission limit as batch preparation. Call the returned release once.
// Do not hold it across another admission or SDK transfer.
func (r *ResourceBudget) AdmitBackground(ctx context.Context) (func(), error) {
	return r.admitFile(ctx, context.Background())
}
func (r *ResourceBudget) admitFile(ctx, engine context.Context) (func(), error) {
	if _, err := r.acquire(ctx, engine, &r.files, 1, false); err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { r.mu.Lock(); defer r.mu.Unlock(); r.files.used--; r.updateLocked() }), nil
}
