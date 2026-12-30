package daemon

import (
	"context"
	"sync"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

// Keep this lock separate. Engine callbacks must never wait for queue I/O.
type incoming struct {
	sync.Mutex
	offers map[string]ts.Event
}

func (s *Service) alias(id string) string {
	for name, p := range s.cfg.Peers {
		if p == id {
			return name
		}
	}
	return ""
}
func (s *Service) incomingEvent(ev ts.Event) {
	if ev.ID == "" || ev.Outgoing || s.cfg.Approve == nil {
		return
	}
	if ev.Type == "progress" {
		s.jobs.Observe(ev.ID, ev)
		return
	}
	s.in.Lock()
	defer s.in.Unlock()
	if ev.Type == "offer" {
		alias := s.alias(ev.PeerID)
		if alias == "" {
			return
		}
		if err := s.setStatus(ipc.Job{Handle: ev.ID, State: "offer", Peer: alias, Kind: ev.Kind, Total: ev.Total}); err != nil {
			return
		}
		s.in.offers[ev.ID] = ev
	} else if ev.Type == "accepted" {
		if _, ok := s.in.offers[ev.ID]; ok {
			ev.Type = "running"
			s.in.offers[ev.ID] = ev
			_ = s.setStatus(ipc.Job{Handle: ev.ID, State: "running", Peer: s.alias(ev.PeerID), Kind: ev.Kind, Total: ev.Total})
		}
	} else if _, ok := s.in.offers[ev.ID]; ok {
		delete(s.in.offers, ev.ID)
		_ = s.jobs.Remove(ev.ID)
	}
}
func (s *Service) decision(accept bool) ipc.Handler {
	return func(ctx context.Context, peer, id string) (ipc.Result, error) {
		s.in.Lock()
		ev, ok := s.in.offers[id]
		if !ok || ev.PeerID != peer || ev.Type != "offer" {
			s.in.Unlock()
			return ipc.Result{}, ts.ErrOffer
		}
		pending := ev
		pending.Type = "deciding"
		s.in.offers[id] = pending
		s.in.Unlock()
		defer func() {
			s.in.Lock()
			if current, ok := s.in.offers[id]; ok && current.Type == "deciding" {
				s.in.offers[id] = ev
			}
			s.in.Unlock()
		}()
		if accept && !s.cfg.Approve(ctx, ev) {
			return ipc.Result{}, ts.ErrRejected
		}
		if err := ctx.Err(); err != nil {
			return ipc.Result{}, err
		}
		if !accept {
			return ipc.Result{}, s.engine.Reject(id)
		}
		return ipc.Result{}, s.engine.Accept(id)
	}
}
