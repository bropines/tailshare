// SPDX-License-Identifier: BSD-3-Clause

package extensions

import (
	"context"
	"encoding/json"
	"time"
)

// Publish updates only the named principal's current grant. The stream
// coalesces updates. No history is shared between grants or principals.
func (r *Registry) Publish(principal, id string, version int, payload json.RawMessage) error {
	data, err := object(payload)
	if err != nil || len(data) > MaxBytes-64 {
		return ErrInvalid
	}
	k := key{id, version}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.principals[principal]
	if p == nil || p.grants[k] == nil || r.entries[k].cap.Kind != Event {
		return ErrDenied
	}
	g := p.grants[k]
	if g.cursor == maxSafe {
		return ErrBusy
	}
	g.latest = data
	g.cursor++
	close(g.changed)
	g.changed = make(chan struct{})
	return nil
}

func (r *Registry) poll(ctx context.Context, g *grant, args map[string]any) (json.RawMessage, error) {
	cursor, _ := args["cursor"].(int64)
	wait, _ := args["waitSeconds"].(int64)
	if cursor < 0 || wait < 0 || wait > 15 {
		return nil, ErrInvalid
	}
	r.mu.Lock()
	if cursor > g.cursor {
		r.mu.Unlock()
		return nil, ErrInvalid
	}
	if wait > 0 && cursor == g.cursor {
		changed := g.changed
		r.mu.Unlock()
		timer := time.NewTimer(time.Duration(wait) * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		case <-timer.C:
		}
		r.mu.Lock()
	}
	defer r.mu.Unlock()
	if g.ctx.Err() != nil {
		return nil, ErrDenied
	}
	reply := struct {
		Cursor int64           `json:"cursor"`
		Event  json.RawMessage `json:"event,omitempty"`
	}{Cursor: g.cursor}
	if g.cursor > cursor {
		reply.Event = g.latest
	}
	return json.Marshal(reply)
}
