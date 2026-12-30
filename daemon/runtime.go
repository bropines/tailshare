package daemon

import (
	"context"
	"sync"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

// Settings describes the effective configuration of the service. Workers
// constrains newly scheduled outbox jobs. The host applies transport, Drive
// and transfer limits and reports the resulting values here. Never put a
// device name, address or credential in Transport.
type Settings struct {
	Workers        int
	Drive          bool
	Transport      string
	MaxStreams     int
	BytesPerSecond int64
}

// ApplySettings resolves an approved, single-use host selection bound to this
// ClientFingerprint, peer, action and current configuration. Check ctx before
// committing, persist changes in the host, then return the complete effective
// settings. Never interpret a selection as a path or URL. Concurrent change
// requests receive busy. Callbacks run without scheduler or engine locks.
type ApplySettings func(ctx context.Context, peer, handle string, current Settings) (Settings, error)

// Runtime opts into state snapshots, cursor replay and host actions. The
// scheduler starts online unless StartOffline is set. History defaults to 128
// changes, with a maximum of 1024. Nil callbacks disable the respective verbs.
type Runtime struct {
	History                  int
	StartOffline             bool
	Initial                  Settings
	Drive, Transport, Limits ApplySettings
}

type runtimeState struct {
	change sync.Mutex // serializes host changes without holding Service.mu
	// The remaining fields are protected by Service.mu.
	settings Settings
	revision uint64
}

func (s *Service) workerLimit() int {
	if s.cfg.Runtime == nil {
		return s.cfg.Workers
	}
	return s.runtime.settings.Workers
}

func (s *Service) runtimeView() ipc.RuntimeState {
	v := s.runtime.settings
	return ipc.RuntimeState{Online: !s.offline, Running: s.started.Load(), Workers: v.Workers, WorkerCeiling: s.cfg.Workers, Drive: v.Drive, Transport: v.Transport, MaxStreams: v.MaxStreams, BytesPerSecond: v.BytesPerSecond, ConfigRevision: s.runtime.revision}
}
func (s *Service) publishRuntime() {
	if s.cfg.Runtime != nil {
		_ = s.jobs.PublishState(s.runtimeView())
	}
}

func (s *Service) initRuntime() error {
	if s.cfg.Runtime == nil {
		return nil
	}
	if s.cfg.IPC != nil && !s.cfg.IPC.SessionInfo {
		return ts.ErrProtocol
	}
	r := *s.cfg.Runtime
	if r.History == 0 {
		r.History = 128
	}
	if r.Initial.Workers == 0 {
		r.Initial.Workers = s.cfg.Workers
	}
	s.cfg.Runtime = &r
	s.offline = r.StartOffline
	s.runtime.settings = r.Initial
	s.runtime.revision = 1
	return s.jobs.EnableState(s.runtimeView(), r.History)
}

// UpdateSettings publishes a host-side configuration change. Also call it for
// policy changes invisible in Settings. It increments configRevision, wakes
// subscribers and adjusts worker admission without cancelling active jobs.
// Return ErrBusy if another change is in progress. Never call from ApplySettings.
func (s *Service) UpdateSettings(next Settings) error {
	if s.cfg.Runtime == nil {
		return ts.ErrRejected
	}
	if !s.runtime.change.TryLock() {
		return ts.ErrBusy
	}
	defer s.runtime.change.Unlock()
	return s.applySettings(next)
}

func (s *Service) applySettings(next Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return ts.ErrClosed
	}
	before := s.runtime.settings
	if next.Workers == 0 {
		next.Workers = before.Workers
	}
	s.runtime.settings = next
	s.runtime.revision++
	if err := s.jobs.PublishState(s.runtimeView()); err != nil {
		s.runtime.settings = before
		s.runtime.revision--
		return err
	}
	if next.Workers > before.Workers {
		s.signal()
	}
	return nil
}

// NotifyResume recalculates wall-clock deadlines and requests receipt checks
// after OS sleep or a clock adjustment. The current network policy still applies.
func (s *Service) NotifyResume() {
	s.checkReceipts()
	s.signal()
}

func (s *Service) settingsHandler(apply ApplySettings) ipc.Handler {
	return func(ctx context.Context, peer, handle string) (ipc.Result, error) {
		if !s.beginWork() {
			return ipc.Result{}, ts.ErrClosed
		}
		defer s.endWork()
		if !s.runtime.change.TryLock() {
			return ipc.Result{}, ts.ErrBusy
		}
		defer s.runtime.change.Unlock()
		if !s.allowed(peer) || ClientFingerprint(ctx) == "" {
			return ipc.Result{}, ts.ErrRejected
		}
		s.mu.Lock()
		current := s.runtime.settings
		s.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return ipc.Result{}, err
		}
		next, err := apply(ctx, peer, handle, current)
		if err != nil {
			return ipc.Result{}, err
		}
		// A host may have committed just before disconnect. Reflect the actual
		// applied settings even if the caller will never receive this reply.
		return ipc.Result{}, s.applySettings(next)
	}
}
