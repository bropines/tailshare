package ipc

import (
	"sync"

	ts "github.com/bropines/tailshare"
)

// Diagnostics keeps only local timing samples for up to 16 host handles.
// Share only across reconnects of the same principal and profile. The zero value is ready to use.
type Diagnostics struct {
	mu      sync.Mutex
	next    int
	samples [16]sample
}
type sample struct {
	handle          string
	BytesPerSecond  int64
	Window, Retries int
	Stage           string
	Timings         ts.TransferDiagnostics
}

// Observe is safe to call from Config.Event. No file paths, peer IDs or
// content are retained. The host must scope handles to this connection.
func (d *Diagnostics) Observe(handle string, ev ts.Event) {
	if !token(handle) || !ev.Outgoing || ev.Type != "progress" || ev.Diagnostics == nil {
		return
	}
	s := sample{handle, ev.BytesPerSecond, ev.Window, ev.Retries, ev.Diagnostics.DominantStage(), *ev.Diagnostics}
	if !d.mu.TryLock() {
		return
	}
	defer d.mu.Unlock()
	for i, v := range d.samples {
		if v.handle == handle {
			d.samples[i] = s
			return
		}
	}
	d.samples[d.next] = s
	d.next = (d.next + 1) % len(d.samples)
}
func (d *Diagnostics) lookup(handle string) (sample, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range d.samples {
		if v.handle == handle {
			return v, true
		}
	}
	return sample{}, false
}
