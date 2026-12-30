package routes

import (
	"net"
	"time"

	ts "github.com/bropines/tailshare"
)

// Network is the latest host assessment of a path. The zero value disables
// it. Report unknown costs as metered until the OS confirms otherwise.
type Network struct {
	Available bool
	Metered   bool
}

// Policy enables live network updates. A nil Networks map declares all paths
// available and unmetered. Otherwise supply one entry for every path.
type Policy struct {
	Networks     map[string]Network
	AllowMetered bool
	Adaptive     bool // requires parallel mode and Config.OnBlockACK
	// RaceDelay allows a second unmetered dial when the first is slow.
	// Zero disables racing. A positive delay must be below two seconds.
	RaceDelay time.Duration
	Planner   *Planner // optional, requires adaptive scheduling
}

// NewWithPolicy copies the initial network state. The host owns interface
// notifications and must enforce its own trust and cost checks in Path.Dial
// and Path.Validate even if a notification is late.
func NewWithPolicy(peer string, parallel bool, policy Policy, paths ...Path) (*Selector, error) {
	if policy.RaceDelay < 0 || policy.RaceDelay >= pathTimeout {
		return nil, ts.ErrProtocol
	}
	if policy.Adaptive && !parallel || policy.Networks != nil && len(policy.Networks) != len(paths) {
		return nil, ts.ErrProtocol
	}
	s, err := New(peer, parallel, paths...)
	if err != nil {
		return nil, err
	}
	s.raceDelay = policy.RaceDelay
	s.managed, s.adaptive, s.allowMetered = true, policy.Adaptive, policy.AllowMetered
	for _, r := range s.paths {
		r.live = make(map[*connection]struct{})
		if policy.Networks != nil {
			state, ok := policy.Networks[r.Name]
			if !ok {
				return nil, ts.ErrProtocol
			}
			r.stats.Network = state
			r.stats.Eligible = s.allowed(state)
		}
	}
	if err := s.configurePlanner(policy.Planner); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Selector) allowed(n Network) bool {
	return n.Available && (!n.Metered || s.allowMetered)
}

// SetNetwork revokes unavailable or disallowed paths, including pooled
// sockets, active transfers and outstanding dials. To replace a network
// under the same name, revoke it first, then authorize the new one.
func (s *Selector) SetNetwork(name string, n Network) error {
	if name == "" {
		return ts.ErrProtocol
	}
	return s.update(name, n, false)
}

// SetAllowMetered changes permission for all paths of this peer. Disabling
// immediately retires any path currently reported as metered.
func (s *Selector) SetAllowMetered(allow bool) error {
	return s.update("", Network{}, allow)
}

func (s *Selector) update(name string, n Network, allow bool) error {
	if !s.managed {
		return ts.ErrProtocol
	}
	var stale []*connection
	s.mu.Lock()
	if name == "" {
		s.allowMetered = allow
	}
	found := false
	for _, r := range s.paths {
		if name != "" {
			if r.Name != name {
				continue
			}
			r.stats.Network = n
		}
		found = true
		eligible := s.allowed(r.stats.Network)
		if r.stats.Eligible == eligible {
			continue
		}
		r.stats.Eligible = eligible
		r.generation++
		r.stats.Failures = 0
		r.stats.BackoffUntil = time.Time{}
		r.stats.BytesPerSecond = 0
		r.stats.BlockLatency = 0
		r.stats.Latency = 0
		if eligible {
			continue
		}
		for c := range r.live {
			c.retired.Store(true)
			if c.cancel != nil {
				c.cancel()
			} else if c.Conn != nil && !c.closed.Load() {
				stale = append(stale, c)
			}
		}
	}
	s.mu.Unlock()
	// Close may block or invoke adapter callbacks. Never do it under mu.
	for _, c := range stale {
		c.Close()
	}
	if !found {
		return ts.ErrProtocol
	}
	return nil
}

// OnBlockACK is a Config.OnBlockACK callback for this selector. It only
// learns from successful transfers on its own authenticated connections.
// Ignore tiny blocks for scheduling because fixed request costs dominate.
func (s *Selector) OnBlockACK(peer string, raw net.Conn, bytes int64, elapsed time.Duration) {
	c, ok := raw.(*connection)
	if !ok || c.s != s || peer != s.peer || bytes <= 0 || elapsed <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := c.r
	if c.retired.Load() || c.closed.Load() || c.generation != r.generation {
		return
	}
	r.stats.ACKs++
	if bytes < 64<<10 {
		return
	}
	s.samples++
	r.lastSample = s.samples
	rate := float64(bytes) / elapsed.Seconds()
	if r.stats.BytesPerSecond == 0 {
		r.stats.BytesPerSecond = rate
		r.stats.BlockLatency = elapsed
	} else {
		// React quickly to a sharp loss of capacity, but require several
		// samples before fully trusting a short-lived speed increase.
		factor := 0.25
		if rate < r.stats.BytesPerSecond/4 {
			factor = 0.8
		}
		r.stats.BytesPerSecond += (rate - r.stats.BytesPerSecond) * factor
		r.stats.BlockLatency += (elapsed - r.stats.BlockLatency) / 4
	}
}

// score compares the next connection to each route. Periodically sample
// idle routes again so an earlier slow sample cannot starve them forever.
func (s *Selector) score(r *route, active int) float64 {
	if s.plan != nil {
		if score, ok := s.plannedScore(r, active); ok {
			return score
		}
	}
	rate := r.stats.BytesPerSecond
	if active == 0 && (rate == 0 || s.probeDue(r, rate)) {
		return 1e30 * float64(r.Weight)
	}
	if rate == 0 {
		rate = 1 << 20
	}
	return rate * float64(r.Weight) / float64(active+1) / (1 + min(1, r.stats.BlockLatency.Seconds()))
}

// A probe on a much slower idle route can dominate the cost of a short
// transfer. Space probes by the observed ratio, with bounded starvation.
// As current bandwidth falls the gap contracts, accelerating rediscovery.
func (s *Selector) probeDue(r *route, rate float64) bool {
	age := s.samples - r.lastSample
	if age < 32 {
		return false
	}
	best := rate
	for _, p := range s.paths {
		if p.stats.Eligible {
			best = max(best, p.stats.BytesPerSecond)
		}
	}
	return float64(age) >= min(256, 12*best/rate)
}

// RetireAfterACK tells the SDK to release an idle channel before pooling it.
// A 25% margin avoids churn between paths with similar performance.
func (c *connection) RetireAfterACK() bool {
	s, r := c.s, c.r
	if !s.adaptive {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.retired.Load() || c.closed.Load() {
		return true
	}
	if r.stats.BytesPerSecond == 0 {
		return false
	}
	current := s.score(r, r.stats.Active-1)
	now := time.Now()
	for _, other := range s.paths {
		if other != r && other.stats.Eligible && !other.stats.BackoffUntil.After(now) &&
			s.score(other, other.stats.Active) > current*1.25 {
			return true
		}
	}
	return false
}
