package core

import "time"

const smallFile = 256 << 10

// streamController is owned by the send loop. A change only affects future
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
