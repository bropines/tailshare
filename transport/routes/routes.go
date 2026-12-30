// Package routes selects host-authorized network paths for one TailShare
// peer. It never discovers interfaces, pairs devices or replays requests.
// All paths must terminate on the SAME receiving Engine and stable peer ID.
package routes

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	ts "github.com/bropines/tailshare"
)

// Path.Dial must respect its context and verify the host profile on every
// call. Only network failures permit fallback. Validate is required for reuse.
type Path struct {
	Name     string
	Dial     func(context.Context, string) (net.Conn, error)
	Validate func(context.Context, string, net.Conn) error
	Weight   int // relative capacity in parallel mode, 1..1000 (default 1)
}

// Stats describes one path. Active includes pending dials and pooled
// sockets. Failures counts consecutive waves of network errors. Latency
// measures the last successful dial, excluding the SDK TLS handshake.
type Stats struct {
	Name             string
	Active, Failures int
	Dials            uint64
	Latency          time.Duration
	BackoffUntil     time.Time
	Network          Network
	Eligible         bool
	ACKs             uint64
	BytesPerSecond   float64
	BlockLatency     time.Duration
}
type route struct {
	group string
	Path
	stats      Stats
	live       map[*connection]struct{}
	lastSample uint64
	generation uint64 // failure epoch at claim, protected by Selector.mu
}
type Selector struct {
	plan                            *planner
	peer                            string
	parallel                        bool
	managed, adaptive, allowMetered bool
	samples                         uint64
	raceDelay                       time.Duration
	mu                              sync.Mutex
	paths                           []*route
}

// New scopes health data and routing policy to one peer. In primary mode
// prefer declaration order. Parallel mode distributes live connections.
func New(peer string, parallel bool, paths ...Path) (*Selector, error) {
	if peer == "" || len(paths) == 0 || len(paths) > maxPaths {
		return nil, ts.ErrProtocol
	}
	s := &Selector{peer: peer, parallel: parallel}
	used := map[string]bool{}
	for _, p := range paths {
		if p.Name == "" || used[p.Name] || p.Dial == nil || p.Weight < 0 || p.Weight > 1000 {
			return nil, ts.ErrProtocol
		}
		used[p.Name] = true
		if p.Weight == 0 {
			p.Weight = 1
		}
		s.paths = append(s.paths, &route{Path: p, stats: Stats{Name: p.Name, Eligible: true, Network: Network{Available: true}}})
	}
	return s, nil
}
func (s *Selector) Stats() []Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Stats, len(s.paths))
	for i, r := range s.paths {
		out[i] = r.stats
	}
	return out
}
func (s *Selector) claim(tried map[*route]bool, cancel context.CancelFunc, speculative bool) *connection {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var options []*route
	for _, p := range s.paths {
		if speculative && (p.stats.Network.Metered || p.stats.BackoffUntil.After(now)) {
			continue
		}
		if !tried[p] && p.stats.Eligible && !s.exhausted(p) {
			options = append(options, p)
		}
	}
	if len(options) == 0 {
		return nil
	}
	sort.SliceStable(options, func(i, j int) bool {
		a, b := options[i], options[j]
		ac, bc := a.stats.BackoffUntil.After(now), b.stats.BackoffUntil.After(now)
		if ac != bc {
			return !ac
		}
		if ac {
			return a.stats.BackoffUntil.Before(b.stats.BackoffUntil)
		}
		if s.adaptive {
			return s.score(a, a.stats.Active) > s.score(b, b.stats.Active)
		}
		if s.parallel {
			return (a.stats.Active+1)*b.Weight < (b.stats.Active+1)*a.Weight
		}
		return false
	})
	r := options[0]
	r.stats.Active++
	r.stats.Dials++
	c := &connection{s: s, r: r, generation: r.generation}
	if s.managed {
		c.cancel = cancel
		r.live[c] = struct{}{}
	}
	return c
}

const pathTimeout = 2 * time.Second

func (s *Selector) Dial(ctx context.Context, peer string) (net.Conn, error) {
	if peer != s.peer {
		return nil, ts.ErrUntrusted
	}
	if s.raceDelay > 0 && len(s.paths) > 1 {
		return s.race(ctx)
	}
	tried := map[*route]bool{}
	var last error
	for len(tried) < len(s.paths) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		attempt, cancel := context.WithTimeout(ctx, pathTimeout)
		c := s.claim(tried, cancel, false)
		if c == nil {
			cancel()
			if last == nil {
				last = net.ErrClosed
			}
			break
		}

		tried[c.r] = true
		conn, err := c.connect(ctx, attempt, cancel)
		if ctx.Err() != nil {
			if conn != nil {
				conn.Close()
			}
			return nil, ctx.Err()
		}
		if err == nil {
			return conn, nil
		}
		if !networkError(err) {
			return nil, err
		}
		last = err
	}
	return nil, last
}

func (c *connection) connect(ctx, attempt context.Context, cancel context.CancelFunc) (*connection, error) {
	s, r := c.s, c.r
	started := time.Now()
	raw, err := r.Dial(attempt, s.peer)
	if err == nil {
		err = attempt.Err()
	}
	cancel()
	if ctx.Err() != nil && (err == nil || networkError(err)) {
		err = ctx.Err()
	}
	if err == nil && raw == nil {
		err = ts.ErrProtocol
	}
	s.mu.Lock()
	c.cancel = nil
	if c.retired.Load() && ctx.Err() == nil && (err == nil || errors.Is(err, context.Canceled) && !policyError(err)) {
		err = net.ErrClosed
	}
	if err == nil {
		c.Conn = raw
		r.stats.Latency = time.Since(started)
	}
	s.mu.Unlock()
	if err == nil {
		return c, nil
	}
	if raw != nil {
		raw.Close()
	}
	retry := ctx.Err() == nil && networkError(err)
	c.release(retry)

	return nil, err
}

func policyError(err error) bool {
	for _, permanent := range []error{os.ErrPermission, ts.ErrProtocol, ts.ErrUntrusted, ts.ErrRejected, ts.ErrClosed, ts.ErrOffer, ts.ErrLink, ts.ErrExpired, ts.ErrFile, ts.ErrBusy} {
		if errors.Is(err, permanent) {
			return true
		}
	}
	return false
}

func networkError(err error) bool {
	if errors.Is(err, context.Canceled) || policyError(err) {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe)
}

func (c *connection) release(failed bool) {
	s, r, gen := c.s, c.r, c.generation
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(r.live, c)
	r.stats.Active--
	if failed && r.generation == gen {
		// Collapse a wave of failures across concurrent streams.
		r.generation++
		r.stats.Failures++
		r.stats.BackoffUntil = time.Now().Add(time.Second << min(5, r.stats.Failures-1))
	}
}

type connection struct {
	watch watchdog
	net.Conn
	s                                   *Selector
	r                                   *route
	once                                sync.Once
	generation                          uint64
	closed, failed, responsive, retired atomic.Bool
	cancel                              context.CancelFunc // pending dial, protected by s.mu
}

// A connect that resets immediately is not a healthy path. Observe socket
// errors, but leave all authentication, request retry and consent to the SDK.
func (c *connection) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	// A peer may close a healthy idle socket after a reply. EOF before
	// any response and truncated reads still count against this path.
	orderly := err == io.EOF && (n > 0 || c.responsive.Load())
	if err != nil && !orderly && !c.closed.Load() && networkError(err) {
		c.failed.Store(true)
	}
	if n > 0 && (err == nil || orderly) && !c.responsive.Load() && c.responsive.CompareAndSwap(false, true) {
		c.s.mu.Lock()
		if c.r.generation == c.generation {
			c.r.stats.Failures = 0
			c.r.stats.BackoffUntil = time.Time{}
		}
		c.s.mu.Unlock()
	}
	return n, err
}

func (c *connection) Write(p []byte) (int, error) {
	if c.retired.Load() {
		return 0, net.ErrClosed
	}
	var n int
	var err error
	if c.s.plan != nil {
		n, err = c.plannedWrite(p)
	} else {
		n, err = c.Conn.Write(p)
	}
	if err != nil && !c.closed.Load() && networkError(err) {
		c.failed.Store(true)
	}
	return n, err
}

func (c *connection) Close() error {
	var err error
	c.once.Do(func() {
		c.closed.Store(true)
		if c.s.plan != nil && c.s.plan.stall > 0 {
			c.watch.mu.Lock()
			if c.watch.timer != nil {
				c.watch.timer.Stop()
				c.watch.timer = nil
			}
			c.watch.mu.Unlock()
		}
		err = c.Conn.Close()
		c.release(c.failed.Load())
	})
	return err
}

// ValidateReuse routes each pool check to the original host adapter.
// Missing validators force a new connection.
func (s *Selector) ValidateReuse(ctx context.Context, peer string, raw net.Conn) error {
	c, ok := raw.(*connection)
	if !ok || c.s != s || peer != s.peer {
		return ts.ErrUntrusted
	}
	if c.closed.Load() || c.retired.Load() || c.failed.Load() || c.r.Validate == nil {
		return net.ErrClosed
	}
	if err := c.r.Validate(ctx, peer, c.Conn); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.retired.Load() || c.closed.Load() || s.exhausted(c.r) {
		return net.ErrClosed
	}
	return nil
}

// Name identifies a raw connection supplied to Config.OnRoute.
func (s *Selector) Name(raw net.Conn) string {
	if c, ok := raw.(*connection); ok && c.s == s {
		return c.r.Name
	}
	return ""
}
