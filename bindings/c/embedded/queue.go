// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"path/filepath"
	"time"
)

func (s *instance) outbox(r controlRequest) result {
	q := s.queue
	if q == nil {
		return result{Code: "unsupported"}
	}
	due := time.Unix(r.Due, 0)
	if r.Due == 0 {
		due = time.Now()
	}
	if r.Due < 0 || r.Due > 253402300799 {
		return result{Code: "invalid"}
	}
	switch r.Op {
	case "outbox_list":
		items, err := q.Jobs()
		if err != nil {
			return reply(nil, err)
		}
		return reply(page(items, r.Offset))
	case "outbox_pause":
		return reply(nil, q.Pause(r.ID))
	case "outbox_remove":
		return reply(nil, q.Remove(r.ID))
	case "outbox_reconcile":
		return reply(q.Reconcile(s.ctx, r.ID))
	case "outbox_next":
		return reply(q.RunNext(s.ctx))
	case "outbox_run":
		return reply(q.RunJob(s.ctx, r.ID))
	case "outbox_retry":
		err := q.Retry(r.ID, due)
		if err == nil {
			s.signalQueue()
		}
		return reply(nil, err)
	case "outbox_enqueue":
		f, err := s.safeSource(r.Path)
		if err != nil {
			return reply(nil, err)
		}
		defer f.Close()
		if r.Name == "" {
			r.Name = filepath.Base(r.Path)
		}
		job, err := q.Enqueue(s.ctx, r.Peer, f, r.Name, due, r.Priority)
		if err == nil {
			s.signalQueue()
		}
		return reply(job, err)
	}
	return result{Code: "invalid"}
}
func (s *instance) signalQueue() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Sleep until the earliest due job or a host mutation. A missing claim
// (clock change or concurrent manual run) is not a delivery outcome.
func (s *instance) schedule() {
	for s.ctx.Err() == nil {
		jobs, err := s.queue.Jobs()
		var due time.Time
		for _, j := range jobs {
			if j.State == "pending" && (due.IsZero() || j.Due.Before(due)) {
				due = j.Due
			}
		}
		var timer <-chan time.Time
		switch {
		case err != nil:
			timer = time.After(time.Minute)
		case due.IsZero():
		case time.Until(due) > 0:
			timer = time.After(min(time.Minute, time.Until(due)))
		default:
			job, err := s.queue.RunNext(s.ctx)
			if job.ID != "" && err == nil {
				continue
			}
			timer = time.After(time.Second)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-timer:
		}
	}
}
