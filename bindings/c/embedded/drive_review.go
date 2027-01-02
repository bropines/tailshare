// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	ts "github.com/bropines/tailshare"
)

// Only one approval may be pending. Incoming peers cannot enqueue dialogs.
// Tokens never cross the wire and are consumed at most once.
type driveReview struct {
	id, kind string
	answer   chan bool
	payload  []byte
	read     int64
}

func (s *instance) askDrive(ctx context.Context, kind string, offer any) bool {
	d := &s.ds
	d.reviewMu.Lock()
	if d.prompt != nil || s.ctx.Err() != nil || ctx.Err() != nil {
		d.reviewMu.Unlock()
		return false
	}
	payload, err := json.Marshal(offer)
	if err != nil {
		d.reviewMu.Unlock()
		return false
	}
	var token [16]byte
	rand.Read(token[:])
	p := &driveReview{id: hex.EncodeToString(token[:]), kind: kind, answer: make(chan bool, 1), payload: payload}
	d.prompt = p
	d.reviewMu.Unlock()
	defer func() {
		d.reviewMu.Lock()
		if d.prompt == p {
			d.prompt = nil
		}
		d.reviewMu.Unlock()
	}()
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return false
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	case ok := <-p.answer:
		return ok && ctx.Err() == nil && s.ctx.Err() == nil
	}
}

const promptPage = 512 << 10

func (d *driveState) decision(r driveRequest) result {
	d.reviewMu.Lock()
	defer d.reviewMu.Unlock()
	p := d.prompt
	if p == nil || r.ID != "" && r.ID != p.id {
		return driveResult(nil, ts.ErrOffer)
	}
	if r.Op == "drive_decide" {
		if r.ID != p.id || r.Allow == nil || *r.Allow && p.read != int64(len(p.payload)) {
			return result{Code: "invalid"}
		}
		d.prompt = nil
		p.answer <- *r.Allow
		return result{Code: "ok"}
	}
	if r.Offset > p.read || r.Offset != 0 && r.ID != p.id {
		return result{Code: "invalid"}
	}
	out := map[string]any{"kind": p.kind}
	if len(p.payload) <= promptPage {
		out["review"] = json.RawMessage(p.payload)
		p.read = int64(len(p.payload))
	} else {
		// Large two-way reviews must fit C's fixed reply. Return base64 pages
		// of one immutable JSON document, never a lossy or truncated summary.
		end := min(r.Offset+promptPage, int64(len(p.payload)))
		out["bytes"] = p.payload[r.Offset:end]
		out["total"] = len(p.payload)
		p.read = max(p.read, end)
	}
	return result{Code: "ok", ID: p.id, Data: out}
}
