package core

import (
	"container/list"
	"sync"
	"time"
)

const smallFile = 256 << 10

// streamController is protected by streamWindows.mu. A change only affects future
// dispatches: already-started chunks are never cancelled to enforce a decrease.
type streamController struct {
	lanes, limit int
	tiny         bool

	epoch int
	count int
	bytes int64
	busy  time.Duration

	// Before doubling, remember the last useful window for rollback.
	previous int
	baseline float64
	hold     int
}

func newStreamController(limit int, list []entry) streamController {
	limit = min(StreamLimit, max(1, limit))
	c := streamController{lanes: min(4, limit), limit: limit, tiny: true}
	for _, file := range list {
		if file.Total > smallFile {
			c.tiny = false
			break
		}
	}
	return c
}

func (c *streamController) reset(lanes, hold int) {
	c.epoch++
	c.lanes = max(1, min(c.limit, lanes))
	c.count, c.bytes, c.busy = 0, 0, 0
	c.hold = hold
	c.previous, c.baseline = 0, 0
}

// A group of simultaneous retries should cut the window only once. Ignore
// late samples from the old setting, including when a later probe returns
// to the same number of lanes.
func (c *streamController) failure(epoch int) {
	if epoch == c.epoch {
		c.reset(c.lanes/2, 4)
	}
}

func (c *streamController) ack(epoch int, n int64, elapsed time.Duration) {
	if epoch != c.epoch || c.limit == 1 {
		return
	}
	if elapsed >= 5*time.Second {
		c.failure(epoch)
		return
	}
	// In batches of tiny objects the fixed request cost dominates. Fill
	// available slots on ACKs, without extrapolating from them to bulk data.
	if c.tiny && c.hold == 0 && elapsed < time.Second {
		c.lanes = min(c.lanes+1, c.limit)
		return
	}
	if !c.tiny && n <= smallFile {
		return
	}
	c.count++
	c.bytes += n
	c.busy += max(time.Microsecond, elapsed)
	if c.count < c.lanes {
		return
	}
	// Sum work per occupied lane instead of sampling ACK spacing, which
	// can approach zero when several requests finish in the same tick.
	rate := float64(c.bytes) * float64(c.lanes) / c.busy.Seconds()
	mean := c.busy / time.Duration(c.count)
	c.count, c.bytes, c.busy = 0, 0, 0

	if c.previous != 0 {
		// A capped step (e.g. 16 -> 17) cannot gain 12% even under ideal
		// scaling. Require half its ideal gain or 12%, whichever is less.
		gain := min(.12, .5*float64(c.lanes-c.previous)/float64(c.previous))
		if rate < c.baseline*(1+gain) {
			c.reset(c.previous, 6)
			return
		}
	}
	if c.previous == 0 && c.baseline > 0 && rate < c.baseline*.65 {
		c.failure(epoch)
		return
	}
	c.previous, c.baseline = 0, rate
	if c.hold > 0 {
		c.hold--
		return
	}
	if c.lanes == c.limit || mean >= 2*time.Second {
		return
	}
	c.previous = c.lanes
	c.lanes = min(c.limit, c.lanes*2)
	c.epoch++
}

// Concurrent bulk transfers to one peer measure a single path. Summing
// independent estimates rewards taking bandwidth from a sibling transfer.
// This lock covers only dispatch bookkeeping, never I/O or callbacks.
type streamWindows struct {
	mu    sync.Mutex
	peers map[string]*peerWindow
}

type peerWindow struct {
	streamController
	users, active, warmup int
	waiting               list.List // one FIFO entry per send loop, not per block
}

type streamFlow struct {
	set   *streamWindows
	w     *peerWindow
	peer  string
	entry *list.Element
	ready chan struct{}
}

func (s *streamWindows) join(peer string, limit int, list []entry) *streamFlow {
	c := newStreamController(limit, list)
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.peers[peer]
	// A tiny batch keeps its own latency policy and can bypass a saturated
	// bulk window. Both still acquire the engine's priority upload slots.
	if c.tiny {
		w = &peerWindow{streamController: c}
	} else if w == nil {
		if s.peers == nil {
			s.peers = make(map[string]*peerWindow)
		}
		w = &peerWindow{streamController: c, warmup: c.lanes}
		s.peers[peer] = w
	} else if c.limit < w.limit {
		// Keep the most conservative advertised cap for this group.
		w.limit = c.limit
		w.reset(w.lanes, 0)
		w.warmup = w.lanes
	}
	w.users++
	return &streamFlow{set: s, w: w, peer: peer, ready: make(chan struct{}, 1)}
}

func (w *peerWindow) wake() {
	if first := w.waiting.Front(); first != nil && w.active < w.lanes {
		select {
		case first.Value.(chan struct{}) <- struct{}{}:
		default:
		}
	}
}

// A blocked send loop must keep processing its own completions. A wakeup
// is a hint to recheck capacity, not a reservation that can leak on cancel.
func (f *streamFlow) reserve() (int, <-chan struct{}) {
	f.set.mu.Lock()
	defer f.set.mu.Unlock()
	w := f.w
	if w.active >= w.lanes || w.waiting.Front() != f.entry {
		if f.entry == nil {
			f.entry = w.waiting.PushBack(f.ready)
		}
		return 0, f.ready
	}
	f.dequeue()
	w.active++
	w.wake()
	return w.epoch, nil
}

// Caller holds set.mu. A cancelled flow must not block other jobs while
// it drains outstanding I/O.
func (f *streamFlow) dequeue() {
	if f.entry != nil {
		f.w.waiting.Remove(f.entry)
		f.entry = nil
	}
}
func (f *streamFlow) stopWaiting() {
	f.set.mu.Lock()
	defer f.set.mu.Unlock()
	f.dequeue()
	f.w.wake()
}

func (f *streamFlow) leave() {
	f.set.mu.Lock()
	defer f.set.mu.Unlock()
	w := f.w
	f.dequeue()
	w.wake()
	w.users--
	if w.users == 0 && !w.tiny {
		delete(f.set.peers, f.peer)
	}
}

func (f *streamFlow) failure(epoch int) {
	f.set.mu.Lock()
	defer f.set.mu.Unlock()
	if epoch == f.w.epoch {
		f.w.failure(epoch)
		f.w.warmup = 0
	}
}

func (f *streamFlow) complete(epoch int, n int64, t blockTiming, success bool) int {
	f.set.mu.Lock()
	defer f.set.mu.Unlock()
	w := f.w
	w.active--
	if !success {
		f.dequeue()
	} else if epoch == w.epoch {
		// The first wave after adding lanes started with a partly empty
		// bottleneck. Its shorter service times aren't a sustained gain.
		if w.warmup > 0 && t.exchange-t.local < 5*time.Second {
			w.warmup--
		} else {
			before := w.lanes
			w.observe(epoch, n, t)
			if w.lanes > before && !w.tiny {
				w.warmup = w.lanes
			}
		}
	}
	w.wake()
	return w.lanes
}
