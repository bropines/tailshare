// Package daemon runs the optional TailShare background scheduler. It owns
// one profile and engine. GUI sessions can attach and detach independently.
package daemon

import (
	"context"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

type Config struct {
	// Sync enables opt-in, persistent synchronization of approved directories.
	Sync *SyncConfig
	// Runtime enables controller state replay and optional scoped host actions.
	Runtime *Runtime
	// ExclusiveProfile takes a nonblocking process lock on the private
	// OutboxDir before opening it. Every host sharing it must opt in.
	ExclusiveProfile bool
	// Approve enables incoming offer notifications and host.accept/reject.
	// Ask the user about this exact offer. False leaves the offer pending.
	Approve func(context.Context, ts.Event) bool
	// IPC is disabled unless a separate identity and explicit local client grants are configured.
	IPC    *Access
	Engine ts.Config
	// Peers maps local aliases to stable peer IDs. Treat it as an allowlist.
	Peers map[string]string
	// OutboxDir enables durable outgoing snapshots. Quota is mandatory.
	OutboxDir string
	Quota     int64
	Workers   int
	// Open resolves a local single-use file selection for exactly one peer.
	// It must reject expired handles. Never interpret a handle as a path.
	Open func(ctx context.Context, peer, handle string) (*os.File, string, error)
}

type attempt struct {
	peer          string
	stop, discard context.CancelFunc
	remove, pause bool
}
type Service struct {
	sync     syncScheduler
	runtime  runtimeState
	lease    *profileLease
	check    chan struct{}
	in       incoming
	auth     *authority
	engine   *ts.Engine
	queue    *ts.Outbox
	cfg      Config
	ctx      context.Context
	stop     context.CancelFunc
	jobs     ipc.Jobs
	diag     ipc.Diagnostics
	started  atomic.Bool
	wake     chan struct{}
	mu       sync.Mutex
	active   map[string]*attempt
	statusMu sync.Mutex // never held over queue I/O
	history  []string
	offline  bool
	workers  sync.WaitGroup
}

var aliasPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

func New(cfg Config) (*Service, error) {
	// Lock exactly the same path that OpenOutbox will recover.
	if cfg.OutboxDir != "" {
		cfg.OutboxDir = filepath.Clean(cfg.OutboxDir)
	}
	if cfg.Workers == 0 {
		cfg.Workers = 2
	}
	if cfg.Workers < 1 || cfg.Workers > 32 || len(cfg.Peers) == 0 {
		return nil, ts.ErrProtocol
	}
	cfg.Peers = maps.Clone(cfg.Peers)
	ids := map[string]bool{}
	for name, id := range cfg.Peers {
		if !aliasPattern.MatchString(name) || id == "" || ids[id] {
			return nil, ts.ErrProtocol
		}
		ids[id] = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{check: make(chan struct{}, 1), cfg: cfg, ctx: ctx, stop: cancel, wake: make(chan struct{}, 1), active: map[string]*attempt{}}
	s.in.offers = map[string]ts.Event{}
	if err := s.initRuntime(); err != nil {
		cancel()
		return nil, err
	}
	if cfg.IPC != nil {
		a, err := newAuthority(cfg)
		if err != nil {
			cancel()
			return nil, err
		}
		s.auth = a
	}
	event := cfg.Engine.Event
	cfg.Engine.NotifyDecision = cfg.Engine.NotifyDecision || cfg.Approve != nil
	cfg.Engine.Event = func(ev ts.Event) {
		s.incomingEvent(ev)
		if ev.Outgoing && ev.Tag != "" {
			s.jobs.Observe(ev.Tag, ev)
			s.diag.Observe(ev.Tag, ev)
		}
		if event != nil && (s.cfg.Engine.NotifyDecision || ev.Type != "accepted" && ev.Type != "rejected") {
			event(ev)
		}
	}
	var err error
	if cfg.ExclusiveProfile {
		if cfg.Quota < 1 {
			cancel()
			return nil, ts.ErrFile
		}
		s.lease, err = lockProfile(cfg.OutboxDir)
		if err != nil {
			cancel()
			return nil, err
		}
	}
	s.engine, err = ts.New(cfg.Engine)
	if err != nil {
		cancel()
		if s.lease != nil {
			s.lease.release(true)
		}
		return nil, err
	}
	if cfg.OutboxDir != "" {
		s.queue, err = s.engine.OpenOutbox(cfg.OutboxDir, cfg.Quota)
		if err != nil {
			s.Close()
			return nil, err
		}
		list, err := s.queue.Jobs()
		if err != nil {
			s.Close()
			return nil, err
		}
		for _, j := range list {
			if s.allowed(j.Peer) {
				s.publish(j)
			}
		}
	}
	if err = s.initSync(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Service) allowed(peer string) bool {
	for _, id := range s.cfg.Peers {
		if id == peer && peer != "" {
			return true
		}
	}
	return false
}

// Engine exposes the profile receiver for Serve and explicit host consent.
func (s *Service) Engine() *ts.Engine { return s.engine }
func (s *Service) Close() error {
	s.stop()
	err := s.engine.Close()
	if s.lease != nil {
		s.lease.release(true)
	}
	return err
}

// NotifyNetwork coalesces changes. Offline suspends new work only.
func (s *Service) NotifyNetwork(online bool) {
	s.mu.Lock()
	s.offline = !online
	s.publishRuntime()
	s.mu.Unlock()
	if online {
		s.checkReceipts()
	}
	s.signal()
}
func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) publish(j ts.Job) {
	v := ipc.Job{Handle: j.ID, Peer: s.alias(j.Peer), Kind: "file", Total: j.Size, State: j.State, Code: j.Code}
	if j.State == "delivered" {
		v.Done = j.Size
	}
	s.setStatus(v)
}

// Incoming events can arrive under engine locks. Use only a short status
// lock, independent of scheduler and filesystem work. Evict history only.
func (s *Service) setStatus(v ipc.Job) error {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	for {
		err := s.jobs.Set(v)
		if err != ts.ErrBusy || len(s.history) == 0 {
			return err
		}
		s.jobs.Remove(s.history[0])
		s.history = s.history[1:]
	}
}

// Enqueue snapshots a user-selected file. The caller retains the handle.
func (s *Service) Enqueue(ctx context.Context, peer string, f *os.File, name string, due time.Time, priority int) (ts.Job, error) {
	if !s.beginWork() {
		return ts.Job{}, ts.ErrClosed
	}
	defer s.endWork()
	if s.queue == nil || !s.allowed(peer) {
		return ts.Job{}, ts.ErrRejected
	}
	if s.ctx.Err() != nil {
		return ts.Job{}, ts.ErrClosed
	}
	j, err := s.queue.Enqueue(ctx, peer, f, name, due, priority)
	s.admitted(j, err != nil)
	return j, err
}

// Run schedules due work until shutdown. There is no idle polling. The
// caller owns the service lifetime, never use an IPC session's context here.
func (s *Service) Run(ctx context.Context) error {
	if !s.beginWork() {
		return ts.ErrClosed
	}
	defer s.endWork()
	if !s.started.CompareAndSwap(false, true) {
		return ts.ErrBusy
	}
	if ctx.Err() != nil {
		s.Close()
		return ctx.Err()
	}
	s.mu.Lock()
	s.publishRuntime()
	s.mu.Unlock()
	stop := context.AfterFunc(ctx, s.stop)
	defer stop()
	defer s.workers.Wait()
	defer s.Close()
	if s.queue != nil {
		s.workers.Add(1)
		go s.reconcileLoop()
		s.checkReceipts()
	}
	failures := make(chan error, s.cfg.Workers)
	for s.ctx.Err() == nil {
		next, err := s.schedule(failures)
		if err != nil {
			return err
		}
		if due := s.scheduleSync(); !due.IsZero() && (next.IsZero() || due.Before(next)) {
			next = due
		}
		var timer *time.Timer
		var due <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(time.Until(next))
			due = timer.C
		}
		select {
		case <-s.ctx.Done():
		case <-s.wake:
		case <-due:
		case err = <-failures:
		}
		if timer != nil {
			timer.Stop()
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
func (s *Service) schedule(failures chan<- error) (time.Time, error) {
	if s.queue == nil {
		return time.Time{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offline || len(s.active) >= s.workerLimit() {
		return time.Time{}, nil
	}
	jobs, err := s.queue.Jobs()
	if err != nil {
		return time.Time{}, err
	}
	var next time.Time
	for _, j := range jobs {
		if j.State != "pending" || !s.allowed(j.Peer) || s.active[j.ID] != nil {
			continue
		}
		if j.Due.After(time.Now()) {
			if next.IsZero() || j.Due.Before(next) {
				next = j.Due
			}
			continue
		}
		ctx, cancel := context.WithCancel(s.ctx)
		ctx, discard := ts.WithDiscardOnCancel(ctx)
		a := &attempt{peer: j.Peer, stop: cancel, discard: discard}
		s.active[j.ID] = a
		j.State = "running"
		j.Code = ""
		s.publish(j)
		s.workers.Add(1)
		go s.execute(ctx, j, a, failures)
		if len(s.active) == s.workerLimit() {
			return time.Time{}, nil
		}
	}
	return next, nil
}
func (s *Service) execute(ctx context.Context, initial ts.Job, a *attempt, failures chan<- error) {
	defer s.workers.Done()
	defer a.stop()
	j, err := s.queue.RunJob(ctx, initial.ID)
	// RunJob returns an empty job after a clock step or lost claim.
	// Keep the worker slot until the durable state has been rechecked,
	// without blocking scheduler commands during queue I/O.
	lost := j.ID == "" && ctx.Err() == nil && (err == nil || err == ts.ErrBusy || err == ts.ErrOffer)
	if lost {
		j, err = s.recheckClaim(ctx, initial)
	}
	s.mu.Lock()
	delete(s.active, initial.ID)
	if lost && err == nil && j.ID == "" {
		s.jobs.Remove(initial.ID)
		s.mu.Unlock()
		s.signal()
		return
	}
	if j.ID == "" && ctx.Err() != nil {
		if !a.remove && !a.pause {
			s.mu.Unlock()
			return
		}
		j = initial
		j.State = "pending"
		j.Code = "cancelled"
		err = nil
	}
	if j.ID == "" {
		initial.State = "uncertain"
		initial.Code = ts.ErrorCode(err)
		s.publish(initial)
	}
	if j.ID != "" {
		if a.pause && !a.remove && j.State == "pending" {
			if pauseErr := s.queue.Pause(j.ID); pauseErr == nil {
				j.State = "paused"
			} else {
				err = pauseErr
			}
		}
		if a.remove && j.State != "delivered" {
			if removeErr := s.queue.Remove(j.ID); removeErr == nil {
				j.State = "cancelled"
			} else {
				err = removeErr
			}
		}
		if j.State == "delivered" || j.State == "cancelled" {
			s.remember(j.ID)
		}
		s.publish(j)
	}
	s.mu.Unlock()
	if j.ID == "" || err != nil && j.Code != ts.ErrorCode(err) {
		if err == nil {
			err = ts.ErrOffer
		}
		select {
		case failures <- err:
		case <-s.ctx.Done():
		}
	}
	s.signal()
}

func (s *Service) recheckClaim(ctx context.Context, initial ts.Job) (ts.Job, error) {
	jobs, err := s.queue.Jobs()
	if err != nil {
		return ts.Job{}, err
	}
	for _, current := range jobs {
		if current.ID != initial.ID || current.Peer != initial.Peer {
			continue
		}
		if current.State == "pending" && !current.Due.After(time.Now()) {
			// A second claimant may not have committed its state yet.
			// Avoid a tight loop if its claim is still held.
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		return current, nil
	}
	return ts.Job{}, nil
}

func (s *Service) remember(id string) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if len(s.history) >= 64 {
		s.jobs.Remove(s.history[0])
		s.history = s.history[1:]
	}
	s.history = append(s.history, id)
}

// Cancel explicitly discards a pending snapshot and requests remote discard
// for active Partial v2. A completed delivery cannot be revoked.
func (s *Service) Cancel(peer, id string) error {
	if !s.beginWork() {
		return ts.ErrClosed
	}
	defer s.endWork()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return ts.ErrClosed
	}
	if s.queue == nil || !s.allowed(peer) {
		return ts.ErrRejected
	}
	if a := s.active[id]; a != nil {
		if a.peer != peer {
			return ts.ErrUntrusted
		}
		if a.pause {
			return ts.ErrBusy
		}
		a.remove = true
		a.discard()
		return nil
	}
	jobs, err := s.queue.Jobs()
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.ID != id || j.Peer != peer {
			continue
		}
		if err = s.queue.Remove(id); err != nil {
			return err
		}
		j.State = "cancelled"
		s.remember(id)
		s.publish(j)
		s.signal()
		return nil
	}
	return ts.ErrOffer
}

// ServeIPC authenticates one local client before accepting any commands.
// Disconnect does not stop Run. Pass only private OS IPC connections.
func (s *Service) ServeIPC(ctx context.Context, conn net.Conn) error {
	if conn == nil {
		return ts.ErrProtocol
	}
	defer conn.Close()
	if s.auth == nil || s.ctx.Err() != nil || !localAddress(conn.LocalAddr()) || !localAddress(conn.RemoteAddr()) {
		return ts.ErrRejected
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	secure, role, release, err := s.auth.accept(ctx, conn, cancel)
	if err != nil {
		return err
	}
	defer release()
	if role == Agent {
		closeOnCancel := context.AfterFunc(ctx, func() { secure.Close() })
		defer closeOnCancel()
		return s.auth.serveAgent(ctx, secure.pin, secure)
	}
	ctx = context.WithValue(ctx, clientKey{}, secure.pin)
	host := map[string]ipc.Handler{}
	if role == Control {
		s.syncHandlers(host)
	}
	if role == Control && s.cfg.Approve != nil {
		host["accept"] = s.decision(true)
		host["reject"] = s.decision(false)
	}
	if role == Control && s.queue != nil {
		host["reconcile"] = s.reviewHandler(false)
		host["retry"] = s.reviewHandler(true)
		host["pause"] = func(ctx context.Context, peer, id string) (ipc.Result, error) {
			if err := ctx.Err(); err != nil {
				return ipc.Result{}, err
			}
			return ipc.Result{}, s.Pause(peer, id)
		}
		host["cancel"] = func(ctx context.Context, peer, id string) (ipc.Result, error) {
			if err := ctx.Err(); err != nil {
				return ipc.Result{}, err
			}
			return ipc.Result{}, s.Cancel(peer, id)
		}
		if s.cfg.Open != nil {
			host["enqueue"] = func(ctx context.Context, peer, token string) (ipc.Result, error) {
				f, name, err := s.cfg.Open(ctx, peer, token)
				if err != nil {
					return ipc.Result{}, err
				}
				if f == nil {
					return ipc.Result{}, ts.ErrFile
				}
				defer f.Close()
				j, err := s.Enqueue(ctx, peer, f, name, time.Time{}, 0)
				return ipc.Result{Handle: j.ID, Count: j.Size}, err
			}
		}
	}
	peers := s.cfg.Peers
	if role == Observe {
		peers = nil
	}
	cfg := ipc.Config{HostTimeout: 6 * time.Hour, Engine: s.engine, Peers: peers, Resources: s.cfg.Engine.Resources, Diagnostics: &s.diag, Jobs: &s.jobs, Host: host}
	if s.auth.sessionInfo {
		cfg.SessionRole = "observe"
		if role == Control {
			cfg.SessionRole = "control"
		}
	}
	if r := s.cfg.Runtime; role == Control && r != nil {
		cfg.State = true
		for verb, apply := range map[string]ApplySettings{"drive": r.Drive, "transport": r.Transport, "limits": r.Limits} {
			if apply != nil {
				host[verb] = s.settingsHandler(apply)
			}
		}
	}
	if s.auth.idempotentEnqueue && host["enqueue"] != nil {
		cfg.EnqueueOnce = s.enqueueOnce
	}
	return ipc.Serve(ctx, secure, cfg)
}

// PeerTarget resolves an immutable profile alias and its current transfer
// fingerprint. Recreate capability grants after a device is re-paired.
func (s *Service) PeerTarget(alias string) (id, pin string, ok bool) {
	id = s.cfg.Peers[alias]
	if id == "" || s.ctx.Err() != nil {
		return "", "", false
	}
	pin = s.cfg.Engine.Pin(id)
	if !validPin(pin) {
		return "", "", false
	}
	return id, pin, true
}
