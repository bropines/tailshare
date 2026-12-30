package ipc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"

	ts "github.com/bropines/tailshare"
)

// RuntimeState is a path-free view of a profile supplied by the host. The
// scheduler publishes settings and connectivity alongside job transitions.
// Zero limits indicate host defaults. Runtime cursors are unrelated to the
// jobs.snapshot revision, even if they happen to have the same number.
type RuntimeState struct {
	Online         bool   `json:"online"`
	Running        bool   `json:"running"`
	Workers        int    `json:"workers"`
	WorkerCeiling  int    `json:"workerCeiling"`
	Drive          bool   `json:"drive"`
	Transport      string `json:"transport"`
	MaxStreams     int    `json:"maxStreams"`
	BytesPerSecond int64  `json:"bytesPerSecond"`
	ConfigRevision uint64 `json:"configRevision"`
}

func (s RuntimeState) valid() bool {
	return s.Workers >= 1 && s.Workers <= s.WorkerCeiling && s.WorkerCeiling <= 32 &&
		s.MaxStreams >= 0 && s.MaxStreams <= 32 && s.BytesPerSecond >= 0 && s.BytesPerSecond <= 1<<40 &&
		(s.Transport == "" || token(s.Transport)) && s.ConfigRevision < 1<<53
}

type stateChange struct {
	Job    Job          `json:"job,omitzero"`
	Remove string       `json:"remove,omitempty"`
	State  RuntimeState `json:"state,omitzero"`
}

type statePage struct {
	Epoch    string       `json:"epoch"`
	Revision uint64       `json:"revision"`
	State    RuntimeState `json:"state"`
	Items    []Job        `json:"items"`
	Next     int          `json:"next,omitempty"`
}
type stateBatch struct {
	Epoch    string        `json:"epoch"`
	Revision uint64        `json:"revision"`
	Changes  []stateChange `json:"changes"`
	More     bool          `json:"more,omitempty"`
}

// Only immutable values are placed in the ring. Jobs.mu protects the jobs,
// settings, cursor, ring and wake-up channel as a single transaction.
type stateLog struct {
	current  RuntimeState
	epoch    string
	revision uint64
	ring     []stateChange
	wait     chan struct{}
}

func newEpoch() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// EnableState allocates one shared replay log for this profile. Call once
// before serving. Only explicitly configured controllers may consume it.
func (j *Jobs) EnableState(initial RuntimeState, capacity int) error {
	if !initial.valid() || capacity < 1 || capacity > 1024 {
		return ts.ErrProtocol
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.log != nil {
		return ts.ErrBusy
	}
	j.log = &stateLog{current: initial, epoch: newEpoch(), ring: make([]stateChange, capacity)}
	return nil
}

// PublishState wakes state watchers on a change. It never advances jobs.watch.
func (j *Jobs) PublishState(state RuntimeState) error {
	if !state.valid() {
		return ts.ErrProtocol
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.log == nil {
		return ts.ErrRejected
	}
	if state != j.log.current {
		j.log.current = state
		j.log.push(stateChange{State: state})
	}
	return nil
}

func (l *stateLog) push(c stateChange) {
	if l.revision == (1<<53)-1 {
		// Keep cursors exactly representable in JavaScript.
		l.epoch = newEpoch()
		l.revision = 0
		clear(l.ring)
	}
	l.ring[l.revision%uint64(len(l.ring))] = c
	l.revision++
	if l.wait != nil {
		close(l.wait)
		l.wait = nil
	}
}

func (j *Jobs) stateSnapshot() (statePage, error) {
	j.mu.Lock()
	if j.log == nil {
		j.mu.Unlock()
		return statePage{}, ts.ErrRejected
	}
	p := statePage{Epoch: j.log.epoch, Revision: j.log.revision, State: j.log.current, Items: make([]Job, 0, len(j.items))}
	for _, x := range j.items {
		p.Items = append(p.Items, x)
	}
	j.mu.Unlock()
	sort.Slice(p.Items, func(i, k int) bool { return p.Items[i].Handle < p.Items[k].Handle })
	return p, nil
}

func (s *session) statePage(r request) (statePage, error) {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	if r.offset == 0 {
		p, err := s.Jobs.stateSnapshot()
		if err != nil {
			return statePage{}, err
		}
		s.stateView = p
	} else if r.epoch != s.stateView.Epoch || r.revision != s.stateView.Revision || int(r.offset) >= len(s.stateView.Items) {
		return statePage{}, ts.ErrExpired
	}
	p := s.stateView
	end := min(int(r.offset)+6, len(p.Items))
	if end < len(p.Items) {
		p.Next = end
	}
	p.Items = p.Items[r.offset:end]
	return p, nil
}

func (j *Jobs) stateWatch(ctx context.Context, r request) (stateBatch, error) {
	for {
		j.mu.Lock()
		l := j.log
		if l == nil {
			j.mu.Unlock()
			return stateBatch{}, ts.ErrRejected
		}
		if r.epoch != l.epoch || r.revision > l.revision || l.revision-r.revision > uint64(len(l.ring)) {
			j.mu.Unlock()
			return stateBatch{}, ts.ErrExpired
		}
		if r.revision < l.revision {
			end := min(l.revision, r.revision+6)
			b := stateBatch{Epoch: l.epoch, Revision: end, Changes: make([]stateChange, 0, end-r.revision), More: end < l.revision}
			for i := r.revision; i < end; i++ {
				b.Changes = append(b.Changes, l.ring[i%uint64(len(l.ring))])
			}
			j.mu.Unlock()
			return b, nil
		}
		if l.wait == nil {
			l.wait = make(chan struct{})
		}
		wait := l.wait
		j.mu.Unlock()
		select {
		case <-ctx.Done():
			return stateBatch{}, ctx.Err()
		case <-wait:
		}
	}
}
