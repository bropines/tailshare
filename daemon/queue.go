package daemon

import (
	"context"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

// Review checks an uncertain delivery before an explicitly requested retry.
// A negative receipt alone never schedules another transmission.
func (s *Service) Review(ctx context.Context, peer, id string, retry bool) (ts.Job, error) {
	if !s.beginWork() {
		return ts.Job{}, ts.ErrClosed
	}
	defer s.endWork()
	if s.ctx.Err() != nil {
		return ts.Job{}, ts.ErrClosed
	}
	if s.queue == nil || !s.allowed(peer) {
		return ts.Job{}, ts.ErrRejected
	}
	s.mu.Lock()
	if s.active[id] != nil {
		s.mu.Unlock()
		return ts.Job{}, ts.ErrBusy
	}
	list, err := s.queue.Jobs()
	s.mu.Unlock()
	if err != nil {
		return ts.Job{}, err
	}
	for _, j := range list {
		if j.ID != id || j.Peer != peer {
			continue
		}
		if j.State != "review" && j.State != "uncertain" && j.State != "paused" {
			return j, ts.ErrBusy
		}
		if j.State == "uncertain" {
			confirmed, err := s.queue.Reconcile(ctx, id)
			if err != nil && !(retry && err == ts.ErrProtocol) {
				return j, err
			}
			if confirmed {
				j.State = "delivered"
				j.Code = "ok"
				s.mu.Lock()
				s.remember(id)
				s.publish(j)
				s.mu.Unlock()
				return j, nil
			}
		}
		if !retry {
			return j, nil
		}
		if err := ctx.Err(); err != nil {
			return j, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ctx.Err() != nil {
			return j, ts.ErrClosed
		}
		if s.active[id] != nil {
			return j, ts.ErrBusy
		}
		// Do not reset a newer operation when concurrent reviews overlap.
		jobs, err := s.queue.Jobs()
		if err != nil {
			return j, err
		}
		for _, current := range jobs {
			if current != j {
				continue
			}
			if err = s.queue.Retry(id, time.Time{}); err != nil {
				return j, err
			}
			j.State = "pending"
			j.Code = ""
			j.Operation = ""
			j.Due = time.Time{}
			j.Attempts = 0
			s.publish(j)
			s.signal()
			return j, nil
		}
		return j, ts.ErrBusy
	}
	return ts.Job{}, ts.ErrOffer
}
func (s *Service) reviewHandler(retry bool) ipc.Handler {
	return func(ctx context.Context, peer, id string) (ipc.Result, error) {
		j, err := s.Review(ctx, peer, id, retry)
		return ipc.Result{Handle: j.ID}, err
	}
}

// Pause retains the local snapshot and remote partial. A started offer may
// still be delivered. Resolve its receipt before offering the file again.
func (s *Service) Pause(peer, id string) error {
	if !s.beginWork() {
		return ts.ErrClosed
	}
	defer s.endWork()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return ts.ErrClosed
	}
	if s.queue == nil || !s.allowed(peer) {
		return ts.ErrRejected
	}
	if a := s.active[id]; a != nil {
		if a.peer != peer {
			return ts.ErrUntrusted
		}
		if a.remove {
			return ts.ErrBusy
		}
		a.pause = true
		a.stop()
		return nil
	}
	jobs, err := s.queue.Jobs()
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.ID != id || j.Peer != peer {
			continue
		}
		if err = s.queue.Pause(id); err != nil {
			return err
		}
		j.State = "paused"
		s.publish(j)
		s.signal()
		return nil
	}
	return ts.ErrOffer
}

// A single bounded status worker runs at startup and when the host signals
// connectivity. No timer polls devices with unknown delivery outcomes.
func (s *Service) reconcileLoop() {
	defer s.workers.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.check:
		}
		jobs, err := s.queue.Jobs()
		if err != nil {
			continue
		}
		for _, j := range jobs {
			if s.ctx.Err() != nil {
				return
			}
			if j.State != "uncertain" || !s.allowed(j.Peer) {
				continue
			}
			s.mu.Lock()
			offline := s.offline
			s.mu.Unlock()
			if offline {
				break
			}
			ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
			// Even a protocol error or a negative response leaves the job for review.
			_, _ = s.Review(ctx, j.Peer, j.ID, false)
			cancel()
		}
	}
}
func (s *Service) checkReceipts() {
	select {
	case s.check <- struct{}{}:
	default:
	}
}
