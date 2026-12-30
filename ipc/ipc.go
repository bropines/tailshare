// Package ipc serves versioned NDJSON on a host-provided private duplex
// stream. The host authenticates the local client and controls all handles.
// No listener, shell, URL opener or filesystem path resolver is provided.
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
)

const (
	Version = 1
	// MaxLine includes the LF terminator, for both requests and replies.
	MaxLine = 4096
)

// Handler implements an explicitly registered host.<verb>. The host resolves
// the opaque handle in its private capability table and checks consent and
// current authorization. Never interpret a handle as a path or command.
// Calls can overlap. Return promptly on cancellation.
type Handler func(ctx context.Context, peerID, handle string) (Result, error)

// Result can return an opaque handle and a count, never arbitrary host text.
type Result struct {
	Handle string `json:"handle,omitempty"`
	Count  int64  `json:"count,omitempty"`
}

// Config scopes one connection to one trusted principal and profile.
// Omit a dependency to disable the corresponding methods. Do not mutate
// maps while serving. Cancel Serve when changing the principal or profile.
type Config struct {
	// SessionRole opts into session.info and announces it on jobs.snapshot.
	// Supply an authenticated role label. Permissions always follow the
	// configured handlers and peers, never the label.
	SessionRole string
	// State opts an authorized controller into the profile replay log.
	State bool
	// EnqueueOnce handles host.enqueue with a client operation key. Never
	// fall back to an ordinary enqueue when a key is supplied.
	EnqueueOnce func(ctx context.Context, peerID, handle, operation string) (Result, error)

	Engine      *ts.Engine
	Resources   *ts.ResourceBudget
	Diagnostics *Diagnostics
	Jobs        *Jobs
	Peers       map[string]string  // local alias to host peer ID
	Host        map[string]Handler // verb without "host."
	MaxActive   int                // 1..32, default 4
	Timeout     time.Duration      // per operation, default 30 seconds
	HostTimeout time.Duration      // host.<verb> override, zero inherits Timeout
}

type session struct {
	Config
	conn      io.ReadWriteCloser
	ctx       context.Context
	stop      context.CancelCauseFunc
	write     sync.Mutex
	mu        sync.Mutex
	active    map[uint64]context.CancelFunc
	watchID   uint64
	viewMu    sync.Mutex
	view      []Job
	stateView statePage
	revision  uint64
	wg        sync.WaitGroup
}

func (c *Config) validate() bool {
	if c.MaxActive == 0 {
		c.MaxActive = 4
	}
	if c.Timeout == 0 {
		c.Timeout = 30 * time.Second
	}
	// Keep the full method inventory within one response frame.
	if c.SessionRole != "" && (!token(c.SessionRole) || len(c.Host) > 32 || c.Jobs == nil) {
		return false
	}
	if c.State {
		if c.SessionRole != "control" || c.Jobs == nil {
			return false
		}
		c.Jobs.mu.Lock()
		enabled := c.Jobs.log != nil
		c.Jobs.mu.Unlock()
		if !enabled {
			return false
		}
	}
	if c.EnqueueOnce != nil && (c.Host["enqueue"] == nil || len(c.Peers) == 0) {
		return false
	}
	for alias, peer := range c.Peers {
		if !token(alias) || peer == "" {
			return false
		}
	}
	for verb, handler := range c.Host {
		if !token(verb) || handler == nil {
			return false
		}
	}
	return c.MaxActive > 0 && c.MaxActive <= 32 && c.Timeout > 0 && c.HostTimeout >= 0
}

// Serve takes ownership of conn. Close must interrupt concurrent Read and
// Write. EOF cancels outstanding operations. Read responses concurrently,
// as a slow reader applies backpressure to this bounded session.
func Serve(parent context.Context, conn io.ReadWriteCloser, cfg Config) error {
	if conn == nil {
		return ts.ErrProtocol
	}
	closeOnce := sync.OnceFunc(func() { _ = conn.Close() })
	defer closeOnce()
	if !cfg.validate() {
		return ts.ErrProtocol
	}
	ctx, stop := context.WithCancelCause(parent)
	s := &session{Config: cfg, conn: conn, ctx: ctx, stop: stop, active: make(map[uint64]context.CancelFunc)}
	context.AfterFunc(ctx, closeOnce)
	defer func() {
		stop(nil)
		closeOnce()
		s.wg.Wait()
	}()
	br := bufio.NewReaderSize(conn, MaxLine)
	var previous uint64
	for {
		line, err := br.ReadSlice('\n')
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err == io.EOF && len(line) == 0 {
			return nil
		}
		if err == bufio.ErrBufferFull || err == io.EOF {
			return ts.ErrProtocol
		}
		if err != nil {
			return err
		}
		r, ok := decode(line)
		if !ok || r.id <= previous {
			return ts.ErrProtocol
		}
		previous = r.id
		s.dispatch(r)
	}
}

func (s *session) dispatch(r request) {
	s.mu.Lock()
	if r.method == "cancel" {
		cancel := s.active[r.target]
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		s.reply(r.id, struct {
			Requested bool `json:"requested"`
		}{cancel != nil}, nil)
		return
	}
	count := len(s.active)
	if s.watchID != 0 {
		count--
	}
	watch := r.method == "jobs.watch" || r.method == "state.watch"
	if (watch && s.watchID != 0) || (!watch && count >= s.MaxActive) {
		s.mu.Unlock()
		s.reply(r.id, nil, ts.ErrBusy)
		return
	}
	timeout := s.Timeout
	if strings.HasPrefix(r.method, "host.") && s.HostTimeout > 0 {
		timeout = s.HostTimeout
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	s.active[r.id] = cancel
	if watch {
		s.watchID = r.id
	}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		result, err := s.invoke(ctx, r)
		s.reply(r.id, result, err)
	}()
}

func (s *session) invoke(ctx context.Context, r request) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	peer := s.Peers[r.peer]
	if r.peer != "" && peer == "" {
		return nil, ts.ErrUntrusted
	}
	switch r.method {
	case "session.info":
		if s.SessionRole != "" {
			return s.info(), nil
		}
	case "peer.capabilities":
		if s.Engine != nil {
			return s.Engine.PeerCapabilities(ctx, peer)
		}
	case "storage":
		if s.Engine != nil {
			return s.Engine.Storage(), nil
		}
	case "resources":
		if s.Resources != nil {
			return s.Resources.Stats(), nil
		}
	case "state.snapshot":
		if s.State {
			return s.statePage(r)
		}
	case "state.watch":
		if s.State {
			return s.Jobs.stateWatch(ctx, r)
		}
	case "jobs.watch":
		if s.Jobs != nil {
			return s.Jobs.watch(ctx, r.revision)
		}
	case "jobs.snapshot":
		if s.Jobs != nil {
			return s.page(r)
		}
	case "job.get":
		if s.Jobs != nil {
			if j, ok := s.Jobs.Get(r.handle); ok {
				return j, nil
			}
			return nil, ts.ErrOffer
		}
	case "diagnostics":
		if s.Diagnostics != nil {
			if sample, ok := s.Diagnostics.lookup(r.handle); ok {
				return sample, nil
			}
			return nil, ts.ErrOffer
		}
	default:
		if verb, ok := strings.CutPrefix(r.method, "host."); ok {
			if h := s.Host[verb]; h != nil {
				var res Result
				var err error
				if r.operation != "" {
					if s.EnqueueOnce == nil {
						return nil, ts.ErrRejected
					}
					res, err = s.EnqueueOnce(ctx, peer, r.handle, r.operation)
				} else {
					res, err = h(ctx, peer, r.handle)
				}
				if err != nil {
					return nil, err
				}
				if res.Count < 0 || res.Handle != "" && !token(res.Handle) {
					return nil, ts.ErrProtocol
				}
				return res, nil
			}
		}
	}
	return nil, ts.ErrRejected
}

func (s *session) reply(id uint64, result any, err error) {
	if err != nil {
		result = nil
	}
	body, e := json.Marshal(struct {
		Version int    `json:"v"`
		ID      uint64 `json:"id"`
		Code    string `json:"code"`
		Result  any    `json:"result,omitempty"`
	}{Version, id, ts.ErrorCode(err), result})
	if e != nil || len(body) >= MaxLine {
		s.stop(ts.ErrProtocol)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	// Release the slot before the client can see the reply. The writer
	// lock bounds pending replies even if the client stops reading.
	s.mu.Lock()
	delete(s.active, id)
	if s.watchID == id {
		s.watchID = 0
	}
	s.mu.Unlock()
	n, e := s.conn.Write(append(body, '\n'))
	if e == nil && n != len(body)+1 {
		e = io.ErrShortWrite
	}
	if e != nil {
		s.stop(e)
	}
}
