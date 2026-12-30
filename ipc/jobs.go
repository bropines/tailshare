package ipc

import (
	"context"
	"sort"
	"sync"

	ts "github.com/bropines/tailshare"
)

const MaxJobs = 512

// Job is a local, path-free status snapshot. State and Code are short
// machine tokens. Hosts own state transitions and decide retention.
type Job struct {
	Peer                        string `json:",omitempty"`
	Kind                        string `json:",omitempty"`
	Handle, State, Code         string
	Done, Total, BytesPerSecond int64
	Window, Retries             int
}

// Jobs retains the latest state of up to 512 operations. Keep it across
// reconnects by the same principal and profile. Reload durable states from
// the host's outbox after process restart. The zero value is ready to use.
type Jobs struct {
	log      *stateLog
	mu       sync.Mutex
	items    map[string]Job
	revision uint64
	changed  chan struct{}
}

func (j *Jobs) signal(x Job, remove string) {
	if j.log != nil {
		j.log.push(stateChange{Job: x, Remove: remove})
	}
	j.revision++
	if j.changed != nil {
		close(j.changed)
		j.changed = nil
	}
}

// Set publishes a complete status, including terminal states. No active or
// completed jobs are silently evicted when the table fills.
func (j *Jobs) Set(x Job) error {
	if x.Peer != "" && !token(x.Peer) || x.Kind != "" && (!token(x.Kind) || len(x.Kind) > 16) || !token(x.Handle) || !token(x.State) || x.Code != "" && !token(x.Code) ||
		x.Done < 0 || x.Done > x.Total || x.BytesPerSecond < 0 || x.Window < 0 || x.Retries < 0 {
		return ts.ErrProtocol
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	prev, ok := j.items[x.Handle]
	if !ok && len(j.items) >= MaxJobs {
		return ts.ErrBusy
	}
	if ok && prev == x {
		return nil
	}
	if j.items == nil {
		j.items = make(map[string]Job)
	}
	j.items[x.Handle] = x
	j.signal(x, "")
	return nil
}

// Observe coalesces progress without waiting for any lock or client. Call
// Set outside the SDK callback for reliable transitions. A delayed progress
// event cannot overwrite a terminal status.
func (j *Jobs) Observe(handle string, e ts.Event) {
	if e.Type != "progress" || !token(handle) || e.Done < 0 || e.Done > e.Total || e.Window < 0 || e.Retries < 0 || e.BytesPerSecond < 0 || !j.mu.TryLock() {
		return
	}
	defer j.mu.Unlock()
	x, ok := j.items[handle]
	if !ok || x.State != "running" || e.Done < x.Done {
		return
	}
	x.Done, x.Total, x.BytesPerSecond = e.Done, e.Total, e.BytesPerSecond
	x.Window, x.Retries = e.Window, e.Retries
	if x != j.items[handle] {
		j.items[handle] = x
		j.signal(x, "")
	}
}

func (j *Jobs) Remove(handle string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.items[handle]; !ok {
		return ts.ErrOffer
	}
	delete(j.items, handle)
	j.signal(Job{}, handle)
	return nil
}

func (j *Jobs) Get(handle string) (Job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	x, ok := j.items[handle]
	return x, ok
}

// Snapshot returns a coherent copy in handle order and its revision.
func (j *Jobs) Snapshot() ([]Job, uint64) {
	j.mu.Lock()
	data := make([]Job, 0, len(j.items))
	for _, x := range j.items {
		data = append(data, x)
	}
	revision := j.revision
	j.mu.Unlock()
	sort.Slice(data, func(a, b int) bool { return data[a].Handle < data[b].Handle })
	return data, revision
}

type notice struct {
	Revision uint64 `json:"revision"`
}

func (j *Jobs) watch(ctx context.Context, revision uint64) (notice, error) {
	j.mu.Lock()
	if j.revision != revision {
		current := j.revision
		j.mu.Unlock()
		return notice{current}, nil
	}
	if j.changed == nil {
		j.changed = make(chan struct{})
	}
	wait := j.changed
	j.mu.Unlock()
	select {
	case <-wait:
		j.mu.Lock()
		current := j.revision
		j.mu.Unlock()
		return notice{current}, nil
	case <-ctx.Done():
		return notice{}, ctx.Err()
	}
}

type page struct {
	SessionInfo bool   `json:"sessionInfo,omitempty"`
	Revision    uint64 `json:"revision"`
	Items       []Job  `json:"items"`
	Next        int    `json:"next,omitempty"`
}

// One frozen page set per connection. Concurrent updates do not shift page
// boundaries or cause a slow client to miss jobs during pagination.
func (s *session) page(r request) (page, error) {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	if r.offset == 0 {
		s.view, s.revision = s.Jobs.Snapshot()
	} else if r.revision != s.revision || int(r.offset) >= len(s.view) {
		return page{}, ts.ErrExpired
	}
	end := min(int(r.offset)+8, len(s.view))
	p := page{SessionInfo: s.SessionRole != "" && r.offset == 0, Revision: s.revision, Items: s.view[r.offset:end]}
	if end < len(s.view) {
		p.Next = end
	}
	return p, nil
}
