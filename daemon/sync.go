package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/internal/core"
	"github.com/bropines/tailshare/ipc"
)

// SyncConfig explicitly opts a locked outbox profile into scheduled folder
// delivery. Allow must enforce current local consent for this exact plan.
// It runs before work, before transmission and before saving a checkpoint.
// Control is optional. It authorizes each authenticated IPC command, including
// retries of interrupted work. Both callbacks must respect cancellation.
type SyncConfig struct {
	Plans   []SyncPlan
	Allow   func(context.Context, SyncPlan) bool
	Control func(ctx context.Context, action, handle, peer string) bool
}

// SyncPlan is trusted host configuration. The default action sends changed
// files to the peer's inbox as a single consent-gated batch. TwoWay opts into
// the built-in exchange between two services with matching plan IDs. Exchange instead
// runs a trusted host implementation, e.g. a two-way merge. That implementation
// owns its checkpoints, byte limits and remote verification. Change ID whenever
// the approved scope changes. Never accept a path or callback from IPC.
type SyncPlan struct {
	ID, Peer, Pin, Directory string
	MaxBytes                 int64
	// Start is used only when creating a new record.
	// A zero Start schedules the first interval from creation. With zero
	// Interval the plan runs only at Start or upon explicit notifications.
	Start             time.Time
	Interval, Timeout time.Duration
	TwoWay            *TwoWaySync
	Exchange          func(ctx context.Context, engine *ts.Engine, plan SyncPlan) error
}

type syncScheduler struct {
	mu     sync.Mutex
	tasks  []*syncTask
	active *syncTask
}
type syncTask struct {
	plan        SyncPlan
	root        os.FileInfo
	actual      string
	path        string
	record      syncRecord
	stop        context.CancelFunc
	again       bool
	busyRetries int
	// Dial collision arbitration. Only populated until a connection wins.
	invite chan net.Conn
	done   chan struct{}
}

func (s *Service) initSync() error {
	if s.cfg.Sync == nil {
		return nil
	}
	cfg := *s.cfg.Sync
	if s.lease == nil || s.queue == nil || cfg.Allow == nil || len(cfg.Plans) == 0 || len(cfg.Plans) > 8 {
		return ts.ErrProtocol
	}
	if err := cleanSyncTemps(s.cfg.OutboxDir); err != nil {
		return err
	}
	s.cfg.Sync = &cfg
	duplex := false
	for _, p := range cfg.Plans {
		if p.Timeout == 0 {
			p.Timeout = 30 * time.Minute
		}
		if !aliasPattern.MatchString(p.ID) || len(p.ID) > 55 || !s.allowed(p.Peer) || !validPin(p.Pin) || !filepath.IsAbs(p.Directory) ||
			p.MaxBytes < 1 || p.MaxBytes > 1<<40 || p.Interval != 0 && p.Interval < time.Second || p.Timeout < time.Second || p.Timeout > 24*time.Hour {
			return ts.ErrProtocol
		}
		if p.TwoWay != nil {
			if p.TwoWay.BusyRetries < 0 || p.TwoWay.BusyRetries > 7 {
				return ts.ErrProtocol
			}
			if p.TwoWay.HistoryBytes < 0 || p.TwoWay.HistoryBytes > 1<<40 || p.TwoWay.HistoryEntries < 0 || p.TwoWay.HistoryEntries > maxHistoryEntries {
				return ts.ErrProtocol
			}
			if p.Exchange != nil || p.TwoWay.Confirm == nil || s.cfg.Engine.Authorize == nil || p.Pin == ts.Fingerprint(s.cfg.Engine.Certificate) {
				return ts.ErrProtocol
			}
			duplex = true
			cp := *p.TwoWay
			p.TwoWay = &cp
		}
		p.Directory = filepath.Clean(p.Directory)
		for _, t := range s.sync.tasks {
			if p.ID == t.plan.ID {
				return ts.ErrProtocol
			}
		}
		t, err := s.loadSync(p)
		if err != nil {
			return err
		}
		s.sync.tasks = append(s.sync.tasks, t)
		if err = s.syncStatus(t); err != nil {
			return err
		}
	}
	if duplex {
		return core.SetSyncHandler(s.engine, s.receiveSync)
	}
	return nil
}

func (s *Service) syncStatus(t *syncTask) error {
	return s.setStatus(ipc.Job{Kind: "sync", Peer: s.alias(t.plan.Peer), Handle: "sync-" + t.plan.ID, State: t.record.State, Code: t.record.Code})
}

// NotifySync queues a change notification from a filesystem watcher or
// another trusted host source. A burst produces one scan plus at most one
// trailing scan while a job is running. This call can write the journal.
func (s *Service) NotifySync(id string) error { return s.changeSync(s.ctx, "", id, "sync_run") }

// PauseSync suspends the timer, drops queued events and cancels in-flight
// work. Already delivered content cannot be withdrawn.
func (s *Service) PauseSync(id string) error { return s.changeSync(s.ctx, "", id, "sync_pause") }

// ResumeSync requests one run and restores the schedule of a paused task.
func (s *Service) ResumeSync(id string) error { return s.changeSync(s.ctx, "", id, "sync_resume") }

// RetrySync explicitly retries a job in review after a failed or interrupted
// attempt. Confirm possible duplicate delivery with the user first.
func (s *Service) RetrySync(id string) error { return s.changeSync(s.ctx, "", id, "sync_retry") }

// ArmSync lets an approved two-way peer initiate the next round after
// review or pause without requiring simultaneous retries on both machines.
// The interval timer restarts after the first successful exchange.
func (s *Service) ArmSync(id string) error { return s.changeSync(s.ctx, "", id, "sync_arm") }

func (s *Service) syncHandlers(host map[string]ipc.Handler) {
	cfg := s.cfg.Sync
	if cfg == nil || cfg.Control == nil {
		return
	}
	for _, action := range []string{"sync_run", "sync_pause", "sync_resume", "sync_retry", "sync_arm"} {
		host[action] = func(ctx context.Context, peer, handle string) (ipc.Result, error) {
			if ClientFingerprint(ctx) == "" || len(handle) <= 5 || handle[:5] != "sync-" || !cfg.Control(ctx, action, handle, peer) {
				return ipc.Result{}, ts.ErrRejected
			}
			return ipc.Result{Handle: handle}, s.changeSync(ctx, peer, handle[5:], action)
		}
	}
}

func (s *Service) changeSync(ctx context.Context, peer, id, action string) error {
	if !s.beginWork() {
		return ts.ErrClosed
	}
	defer s.endWork()
	s.sync.mu.Lock()
	defer s.sync.mu.Unlock()
	if s.ctx.Err() != nil {
		return ts.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, t := range s.sync.tasks {
		if id != t.plan.ID || peer != "" && t.plan.Peer != peer {
			continue
		}
		r := t.record
		if r.State == "storage" {
			return ts.ErrFile
		}
		switch action {
		case "sync_pause":
			if r.State == "review" {
				return ts.ErrBusy
			}
			if r.State == "paused" {
				return nil
			}
			if t.stop != nil {
				t.stop()
			}
			t.again = false
			r.State, r.Next = "paused", time.Time{}
		case "sync_run":
			switch r.State {
			case "paused", "review":
				return ts.ErrBusy
			case "pending":
				return nil
			case "running":
				t.again = true
				return nil
			}
			r.State, r.Next = "pending", time.Now().UTC().Add(250*time.Millisecond)
		case "sync_arm":
			if t.plan.TwoWay == nil || t.stop != nil || r.State != "paused" && r.State != "review" {
				return ts.ErrBusy
			}
			r.State, r.Next = "idle", time.Time{}
		case "sync_resume", "sync_retry":
			if t.stop != nil || action == "sync_resume" && r.State != "paused" || action == "sync_retry" && r.State != "review" {
				return ts.ErrBusy
			}
			r.State, r.Next = "pending", time.Now().UTC()
		default:
			return ts.ErrRejected
		}
		t.busyRetries = 0
		r.Code = ""
		defer s.signal()
		return s.saveSync(t, r)
	}
	return ts.ErrRejected
}

// One independent sync lane per profile. No polling, no duplicate execution,
// and an outbox retry or a slow scan cannot starve the other scheduler.
func (s *Service) scheduleSync() time.Time {
	if s.cfg.Sync == nil {
		return time.Time{}
	}
	s.sync.mu.Lock()
	defer s.sync.mu.Unlock()
	s.mu.Lock()
	offline := s.offline
	s.mu.Unlock()
	if offline || s.sync.active != nil || s.ctx.Err() != nil {
		return time.Time{}
	}
	var next time.Time
	var candidate *syncTask
	for _, t := range s.sync.tasks {
		if due := t.record.Next; !due.IsZero() && (next.IsZero() || due.Before(next)) {
			candidate, next = t, due
		}
	}
	if candidate == nil || next.After(time.Now()) {
		return next
	}
	ctx, ok := s.startSyncLocked(candidate, true)
	if ok {
		s.workers.Add(1)
		go func() { defer s.workers.Done(); s.runSync(ctx, candidate, nil) }()
	}
	return time.Time{}
}

func (s *Service) startSyncLocked(t *syncTask, dial bool) (context.Context, bool) {
	r := t.record
	r.State, r.Next, r.Code = "running", time.Time{}, ""
	if s.saveSync(t, r) != nil {
		s.signal()
		return nil, false
	}
	ctx, cancel := context.WithTimeout(s.ctx, t.plan.Timeout)
	t.stop = cancel
	s.sync.active = t
	if dial && t.plan.TwoWay != nil {
		t.invite = make(chan net.Conn, 1)
		t.done = make(chan struct{})
	}
	return ctx, true
}

func (s *Service) syncAllowed(ctx context.Context, p SyncPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.TwoWay != nil {
		cp := *p.TwoWay
		p.TwoWay = &cp
	}
	if !s.cfg.Sync.Allow(ctx, p) {
		return ts.ErrRejected
	}
	if s.cfg.Engine.Pin(p.Peer) != p.Pin {
		return ts.ErrUntrusted
	}
	if p.TwoWay != nil {
		totals, _ := ctx.Value(treeTotalsKey{}).(treeTotals)
		for _, out := range []bool{false, true} {
			size := totals.receive
			if out {
				size = totals.send
			}
			if !s.cfg.Engine.Authorize(ts.AccessRequest{Kind: "sync", Size: size, PeerID: p.Peer, Pin: p.Pin, Name: p.ID, Outgoing: out}) {
				return ts.ErrRejected
			}
		}
	}
	return ctx.Err()
}

func (s *Service) runSync(ctx context.Context, t *syncTask, incoming net.Conn) {
	s.sync.mu.Lock()
	previous := t.record.Files
	s.sync.mu.Unlock()
	p := t.plan
	ctx = core.WithTarget(ctx, p.Peer, p.Pin)
	err := s.syncAllowed(ctx, p)
	var checkpoint map[string]string
	if err == nil {
		st, e := os.Lstat(p.Directory)
		switch {
		case e != nil || !os.SameFile(st, t.root):
			err = ts.ErrFile
		case p.TwoWay != nil:
			checkpoint, err = s.exchangeTrees(ctx, t, previous, incoming)
		case p.Exchange != nil:
			err = p.Exchange(ctx, s.engine, p)
		default:
			checkpoint, err = s.pushSync(ctx, t, previous)
		}
	}
	if err == nil {
		err = s.syncAllowed(ctx, p)
	}
	s.sync.mu.Lock()
	defer s.sync.mu.Unlock()
	defer s.signal()
	t.stop()
	t.stop = nil
	if t.done != nil {
		close(t.done)
		t.done = nil
	}
	t.invite = nil
	s.sync.active = nil
	again := t.again
	t.again = false
	r := t.record
	// Only a definite refusal before manifest exchange can be retried.
	// Stagger crossed dials by certificate order and free the local lane.
	limit := 4
	if p.TwoWay != nil && p.TwoWay.BusyRetries > 0 {
		limit = p.TwoWay.BusyRetries
	}
	if err == errInviteBusy && r.State == "running" && t.busyRetries < limit {
		delay := 250 * time.Millisecond << t.busyRetries
		if ts.Fingerprint(s.cfg.Engine.Certificate) > p.Pin {
			delay *= 2
		}
		t.busyRetries++
		r.State, r.Code, r.Next = "pending", ts.ErrorCode(ts.ErrBusy), time.Now().UTC().Add(delay)
		_ = s.saveSync(t, r)
		return
	}
	t.busyRetries = 0
	if err == errInviteBusy {
		err = ts.ErrBusy
	}
	if r.State != "running" {
		return
	}
	if err != nil {
		r.State, r.Code = "review", ts.ErrorCode(err)
	} else {
		r.State, r.Code, r.Files = "idle", "ok", checkpoint
		if again {
			r.State, r.Next = "pending", time.Now().UTC().Add(250*time.Millisecond)
		} else if p.Interval > 0 {
			r.Next = time.Now().UTC().Add(p.Interval)
		}
	}
	_ = s.saveSync(t, r)
}
