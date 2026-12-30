package main

import (
	"errors"
	"fmt"
	"github.com/bropines/tailshare"
	"path/filepath"
	"slices"
)

// Only explicit file selections can be retried. Never keep chat payloads,
// clipboard snapshots or their cleanup closures in the failure history.
type failure struct {
	tag, label, peer, reason string
	retry                    *job
}

func (q *scheduler) recordFailure(a *outgoing, err error) {
	if err == nil {
		return
	}
	item := failure{tag: a.tag, label: a.cmd, peer: a.id, reason: err.Error()}
	if a.priority() > 0 && a.remove == nil && len(a.inline) == 0 {
		j := a.job
		j.request = "" // The original UI request has already completed.
		item.retry = &j
		item.label = filepath.Base(j.value)
		if len(j.parts) > 1 {
			item.label += fmt.Sprintf(" + %d", len(j.parts)-1)
		}
	} else {
		item.reason = "Не удалось отправить. Выберите содержимое заново."
		if a.remove != nil {
			item.label = "Clipboard.png"
		}
	}
	q.failures = append([]failure{item}, q.failures[:min(15, len(q.failures))]...)
}
func (q *scheduler) dismissFailure(tag string) {
	q.failures = slices.DeleteFunc(q.failures, func(f failure) bool { return f.tag == tag })
}
func (q *scheduler) retryFailure(tag string, pins *pinStore) error {
	for _, f := range q.failures {
		if f.retry == nil || tag != "" && f.tag != tag {
			continue
		}
		j := *f.retry
		if len(q.pending) >= 32 {
			return errors.New("queue full")
		}
		if j.pin == "" || pins.get(j.id) != j.pin {
			return tailshare.ErrUntrusted
		}
		q.pending = append(q.pending, j)
		q.dismissFailure(f.tag)
		return nil
	}
	return errors.New("no matching failed file")
}
