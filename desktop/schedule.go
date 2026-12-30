package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/bropines/tailshare"
)

// Only the owning event loop mutates a queue. Workers report completion
// with their own ticket, so an older job cannot cancel a newer one.
type scheduler struct {
	pending  []job
	running  []*outgoing
	serial   uint64
	failures []failure
}
type outgoing struct {
	job
	ctx       context.Context
	cancel    context.CancelFunc
	discard   context.CancelFunc
	discarded bool
	paused    bool
	tag       string
	progress  tailshare.Event
}

func (j job) priority() int {
	switch j.cmd {
	case "text", "send", "probe", "clipboard":
		return 0
	case "file":
		if j.source != nil && j.source.Size() <= 1<<20 {
			return 1
		}
	}
	return 2
}
func (q *scheduler) nextTicket() string { q.serial++; return "out-" + strconv.FormatUint(q.serial, 10) }
func (q *scheduler) next(ctx context.Context) *outgoing {
	// Reserve one slot each for interactive messages and small files.
	if len(q.pending) == 0 || len(q.running) >= 5 || ctx.Err() != nil {
		return nil
	}
	idx := -1
	for i, j := range q.pending {
		// Older peers accept only one unanswered text/link per sender.
		if j.priority() == 0 && j.cmd != "probe" && slices.ContainsFunc(q.running, func(a *outgoing) bool {
			return a.id == j.id && a.priority() == 0 && a.cmd != "probe"
		}) {
			continue
		}
		if idx < 0 || j.priority() < q.pending[idx].priority() {
			idx = i
		}
	}
	if idx < 0 {
		return nil
	}
	j := q.pending[idx]
	if len(q.running) >= 5-j.priority() {
		return nil
	}
	q.pending = slices.Delete(q.pending, idx, idx+1)
	tag := j.ticket
	j.ticket = ""
	if tag == "" {
		tag = q.nextTicket()
	}
	ctx = tailshare.WithTag(ctx, tag)
	var cancel context.CancelFunc
	if j.priority() == 0 {
		ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	ctx, discard := tailshare.WithDiscardOnCancel(ctx)
	a := &outgoing{job: j, ctx: ctx, cancel: cancel, discard: discard, tag: tag}
	q.running = append(q.running, a)
	return a
}
func (q *scheduler) finishJob(a *outgoing) {
	a.cancel()
	q.running = slices.DeleteFunc(q.running, func(item *outgoing) bool { return a == item })
}
func (q *scheduler) clear() {
	for _, j := range q.pending {
		j.cleanup()
	}
	q.pending = nil
	q.failures = nil
}
func (q *scheduler) cancelAll() {
	q.clear()
	for _, a := range q.running {
		a.cancel()
	}
}
func (q *scheduler) get(tag string) *outgoing {
	for _, a := range q.running {
		if a.tag == tag {
			return a
		}
	}
	return nil
}
func (j job) cleanup() {
	if j.remove != nil {
		j.remove()
	}
}
func rateText(e tailshare.Event) string {
	if e.Type == "progress" && e.Total > 0 && e.Done == e.Total {
		if e.Outgoing {
			return "  •  Ожидание подтверждения доставки"
		}
		return "  •  Проверка файла"
	}
	if e.BytesPerSecond <= 0 {
		return ""
	}
	out := "  •  " + humanSize(e.BytesPerSecond) + "/с"
	if e.ETASeconds > 0 {
		out += "  •  " + (time.Duration(e.ETASeconds) * time.Second).String()
	}
	return out
}
func (a *outgoing) send(e *tailshare.Engine, pins *pinStore) error {
	defer a.cleanup()
	defer a.cancel()
	if a.pin == "" || pins.get(a.id) != a.pin {
		return tailshare.ErrUntrusted
	}
	return a.job.send(a.ctx, e)
}

type result struct {
	a   *outgoing
	msg string
	err error
}

func (c *console) start(ctx context.Context) {
	for a := c.next(ctx); a != nil; a = c.next(ctx) {
		c.workers.Go(func() {
			err := a.send(c.engine, c.pins)
			msg := "Delivered."
			if a.cmd == "probe" {
				msg = "Ready."
			}
			if err != nil {
				msg = fmt.Sprintf("Failed: %q", err.Error())
			}
			select {
			case c.result <- result{a, msg, err}:
			case <-ctx.Done():
			}
		})
	}
}
