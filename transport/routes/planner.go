package routes

import (
	"math"
	"net"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
)

// Planner configures one peer. Group paths sharing a physical interface
// under the same opaque host label. MeteredBytes limits outbound application
// bytes including TLS on metered sockets, excluding OS and VPN overhead.
type Planner struct {
	Groups       map[string]string
	MeteredBytes int64
	WriteStall   time.Duration
}

type planner struct {
	cap, spent, remaining int64
	stall                 time.Duration
}

func (s *Selector) configurePlanner(p *Planner) error {
	if p == nil {
		return nil
	}
	if !s.adaptive || p.MeteredBytes < 0 || p.WriteStall < 0 || p.WriteStall > time.Minute || p.WriteStall != 0 && p.WriteStall < time.Second {
		return ts.ErrProtocol
	}
	assigned := 0
	for _, r := range s.paths {
		if group, ok := p.Groups[r.Name]; ok {
			if group == "" || len(group) > 64 {
				return ts.ErrProtocol
			}
			r.group = group
			assigned++
		}
	}
	if assigned != len(p.Groups) {
		return ts.ErrProtocol
	}
	s.plan = &planner{cap: p.MeteredBytes, stall: p.WriteStall}
	return nil
}

// SetRemaining supplies an aggregate hint across all transfers for this peer.
// Zero disables end-of-transfer routing. Never changes trust or cost policy.
func (s *Selector) SetRemaining(bytes int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.plan == nil || bytes < 0 {
		return ts.ErrProtocol
	}
	s.plan.remaining = bytes
	return nil
}

type Forecast struct {
	Known          bool
	BytesPerSecond float64
	Remaining      time.Duration
	MeteredBytes   int64
}

// Forecast counts the fastest sampled route per physical group once.
// Rates are per ACK, so this is deliberately conservative for parallel lanes.
func (s *Selector) Forecast() Forecast {
	s.mu.Lock()
	defer s.mu.Unlock()
	var f Forecast
	if s.plan == nil {
		return f
	}
	f.MeteredBytes = s.plan.spent
	groups := map[string]float64{}
	for _, r := range s.paths {
		if !r.stats.Eligible || time.Now().Before(r.stats.BackoffUntil) || s.exhausted(r) {
			continue
		}
		if r.group == "" {
			f.BytesPerSecond += r.stats.BytesPerSecond
		} else {
			groups[r.group] = max(groups[r.group], r.stats.BytesPerSecond)
		}
	}
	for _, v := range groups {
		f.BytesPerSecond += v
	}
	if f.BytesPerSecond > 0 && s.plan.remaining > 0 {
		ns := float64(s.plan.remaining) / f.BytesPerSecond * float64(time.Second)
		if ns < math.MaxInt64 {
			f.Known = true
			f.Remaining = time.Duration(ns)
		}
	}
	return f
}

func (s *Selector) exhausted(r *route) bool {
	return s.plan != nil && r.stats.Network.Metered && s.plan.cap > 0 && s.plan.spent >= s.plan.cap
}

func (s *Selector) plannedScore(r *route, active int) (float64, bool) {
	if s.exhausted(r) {
		return 0, true
	}
	if r.group != "" {
		for _, other := range s.paths {
			if other != r && other.group == r.group {
				active += other.stats.Active
			}
		}
	}
	rate := r.stats.BytesPerSecond
	if rate > 0 && s.plan.remaining > 0 && s.plan.remaining <= 8<<20 {
		// Minimize time to complete a final block. Avoid initiating fresh
		// exploratory probes near the end of a transfer.
		n := float64(min(s.plan.remaining, 4<<20))
		return float64(r.Weight) / (r.stats.Latency.Seconds() + n*float64(active+1)/rate), true
	}
	if s.plan.remaining > 0 && s.plan.remaining <= 8<<20 && rate == 0 {
		for _, other := range s.paths {
			if other.stats.Eligible && other.stats.BytesPerSecond > 0 && !s.exhausted(other) && !time.Now().Before(other.stats.BackoffUntil) {
				return 0, true
			}
		}
	}
	if r.group != "" && active > 0 {
		return max(rate, 1) * float64(r.Weight) / float64(active+1), true
	}
	return 0, false
}

// A write watchdog is active only during blocking output. Idle pooled sockets
// and waiting for consent never trigger it. A timeout retires the connection;
// only the SDK can decide whether the operation is replayable.
type watchdog struct {
	mu     sync.Mutex
	timer  *time.Timer
	due    time.Time
	active int
}

func (c *connection) arm(d time.Duration) {
	w := &c.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active == 0 {
		w.due = time.Now().Add(d)
	}
	w.active++
	if w.timer == nil && !c.closed.Load() {
		w.timer = time.AfterFunc(d, c.expireWrite)
	}
}
func (c *connection) disarm() {
	w := &c.watch
	w.mu.Lock()
	w.active--
	w.mu.Unlock()
}
func (c *connection) expireWrite() {
	w := &c.watch
	w.mu.Lock()
	if w.active == 0 || c.closed.Load() {
		w.timer = nil
		w.mu.Unlock()
		return
	}
	if wait := time.Until(w.due); wait > 0 {
		w.timer.Reset(wait)
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	c.failed.Store(true)
	c.Close()
}

func (c *connection) plannedWrite(b []byte) (int, error) {
	s := c.s
	p := s.plan
	reserved := int64(0)
	s.mu.Lock()
	if c.retired.Load() || c.closed.Load() {
		s.mu.Unlock()
		return 0, net.ErrClosed
	}
	if c.r.stats.Network.Metered {
		reserved = int64(len(b))
		if p.cap > 0 && reserved > p.cap-p.spent {
			s.mu.Unlock()
			return 0, ts.ErrRejected
		}
		p.spent += reserved
	}
	s.mu.Unlock()
	if p.stall > 0 {
		c.arm(p.stall)
	}
	n, err := c.Conn.Write(b)
	if p.stall > 0 {
		c.disarm()
	}
	if reserved != 0 && int64(n) < reserved {
		s.mu.Lock()
		p.spent -= reserved - int64(n)
		s.mu.Unlock()
	}
	return n, err
}

// History is a short-lived in-memory hint for the same peer and network
// generation. Keep it within one trusted profile. It carries no authorization,
// connections, quotas or cooldowns.
type History struct {
	peer, scope string
	at          time.Time
	samples     map[string]historySample
}
type historySample struct {
	rate    float64
	latency time.Duration
	network Network
	group   string
}

// Remember accepts a host-generated token unique to a profile and network
// generation. Discard history on interface, identity or cost changes.
func (s *Selector) Remember(scope string) History {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.plan == nil || scope == "" || len(scope) > 256 {
		return History{}
	}
	h := History{peer: s.peer, scope: scope, at: time.Now(), samples: make(map[string]historySample)}
	for _, r := range s.paths {
		if r.stats.Eligible && r.stats.ACKs > 0 && r.stats.BytesPerSecond > 0 && !h.at.Before(r.stats.BackoffUntil) {
			h.samples[r.Name] = historySample{r.stats.BytesPerSecond, r.stats.BlockLatency, r.stats.Network, r.group}
		}
	}
	return h
}

// Restore seeds only unused routes and ignores hints older than two minutes.
func (s *Selector) Restore(scope string, h History) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.plan == nil || h.peer != s.peer || scope == "" || scope != h.scope || time.Since(h.at) > 2*time.Minute {
		return 0
	}
	count := 0
	for _, r := range s.paths {
		x, ok := h.samples[r.Name]
		if ok && r.stats.Eligible && r.stats.Dials == 0 && r.generation == 0 && x.network == r.stats.Network && x.group == r.group {
			r.stats.BytesPerSecond, r.stats.BlockLatency = x.rate, x.latency
			count++
		}
	}
	return count
}
