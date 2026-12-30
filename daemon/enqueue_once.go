package daemon

import (
	"context"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

type clientKey struct{}

// ClientFingerprint returns the authenticated local certificate fingerprint
// from an IPC callback context. Bind picker grants to this principal, the
// intended recipient and a short expiry. Non-IPC contexts return "".
func ClientFingerprint(ctx context.Context) string {
	pin, _ := ctx.Value(clientKey{}).(string)
	return pin
}

func (s *Service) enqueueOnce(ctx context.Context, peer, token, operation string) (ipc.Result, error) {
	if !s.beginWork() {
		return ipc.Result{}, ts.ErrClosed
	}
	defer s.endWork()
	if !s.allowed(peer) || s.queue == nil || s.cfg.Open == nil {
		return ipc.Result{}, ts.ErrRejected
	}
	j, replay, err := s.queue.EnqueueSelection(ctx, ClientFingerprint(ctx), operation, peer, token, s.cfg.Open)
	s.admitted(j, replay || err != nil)
	if err != nil {
		return ipc.Result{}, err
	}
	return ipc.Result{Handle: j.ID, Count: j.Size}, nil
}

// A directory sync can fail after atomic publication. In that case the
// caller still receives the error, but a visible job must wake the worker.
// Replays may refer to a retired record. Never resurrect it from its ID.
func (s *Service) admitted(j ts.Job, verify bool) {
	if j.ID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A scheduler wake can claim a newly committed job before Enqueue returns.
	if _, exists := s.jobs.Get(j.ID); exists {
		return
	}
	if verify {
		jobs, err := s.queue.Jobs()
		if err != nil {
			s.signal()
			return
		}
		for _, current := range jobs {
			if current.ID == j.ID && s.allowed(current.Peer) {
				s.publish(current)
				s.signal()
				return
			}
		}
		return
	}
	s.publish(j)
	s.signal()
}
