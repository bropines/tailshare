package core

import (
	"fmt"
	"net/http"
)

const feedbackHeader = "TailShare-Feedback"

// A versioned, coarse scheduling hint. No temperature, reason, profile,
// memory counters or device identifiers leave the receiver.
func (cfg *Config) feedbackReply(h http.Header) string {
	if !cfg.ReceiverFeedback || cfg.Resources == nil {
		return ""
	}
	if v := h.Values(feedbackHeader); len(v) != 1 || v[0] != "1" {
		return ""
	}
	return fmt.Sprintf("%s: 1/%d\r\n", feedbackHeader, cfg.Resources.streamLimit())
}

func readFeedback(h http.Header) int {
	v := h.Values(feedbackHeader)
	if len(v) == 1 {
		switch v[0] {
		case "1/1":
			return 1
		case "1/2":
			return 2
		case "1/4":
			return 4
		case "1/32":
			return StreamLimit
		}
	}
	return 0
}

type receiverWindow struct {
	cap     int // zero means unconstrained
	acks    int
	restore int // previously active lanes temporarily withheld by this peer
}

func (r receiverWindow) limit() int {
	if r.cap == 0 {
		return StreamLimit
	}
	return r.cap
}

// Caller holds streamWindows.mu. Tighten immediately across concurrent
// transfers. Only current-epoch ACKs can relax a cap, at most one lane per
// successful window. Only restore previously active lanes. Any further
// growth needs evidence from the normal throughput controller.
func (w *peerWindow) applyFeedback(epoch, hint int) {
	r := &w.feedback
	switch {
	case hint < r.limit():
		r.restore = max(r.restore, w.lanes)
		r.cap, r.acks = hint, 0
		w.limit = min(w.limit, hint)
		w.reset(w.lanes, 0)
		w.warmup = 0
	case epoch != w.epoch:
		return
	case hint == r.limit():
		r.acks = 0
	default:
		r.acks++
		if r.acks >= w.lanes {
			r.acks = 0
			r.cap++
		}
	}
}
