package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

// Simulate a clock step between schedule and RunJob without changing the
// machine clock. The persisted job is no longer due when execute starts.
func TestLostClaimRechecksQueue(t *testing.T) {
	for _, mode := range []string{"later", "paused", "removed"} {
		t.Run(mode, func(t *testing.T) {
			f := makeFixture(t)
			s := f.service(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			src, name, err := f.cfg.Open(ctx, "other", "picker")
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			job, err := s.Enqueue(ctx, "other", src, name, time.Now().Add(time.Hour), 0)
			if err != nil {
				t.Fatal(err)
			}
			<-s.wake
			switch mode {
			case "paused":
				err = s.queue.Pause(job.ID)
			case "removed":
				err = s.queue.Remove(job.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			job.State = "running"
			s.publish(job)
			a := &attempt{peer: job.Peer, stop: cancel}
			s.active[job.ID] = a
			failures := make(chan error, 1)
			s.workers.Add(1)
			s.execute(ctx, job, a, failures)
			if len(s.active) != 0 || len(s.wake) == 0 {
				t.Fatal("claim not released and rescheduled")
			}
			select {
			case failure := <-failures:
				t.Errorf("worker would stop the daemon: %v", failure)
			default:
			}
			current, ok := s.jobs.Get(job.ID)
			if mode == "removed" {
				if ok {
					t.Fatal("stale job", current)
				}
			} else if !ok || current.Code != "" || current.State != map[string]string{"later": "pending", "paused": "paused"}[mode] {
				t.Fatal("wrong state", current)
			}
		})
	}
}

func TestOfferEvictsTerminalHistory(t *testing.T) {
	f := makeFixture(t)
	f.cfg.Approve = func(context.Context, ts.Event) bool { return false }
	s := f.service(t)
	s.publish(ts.Job{ID: "first", Peer: "other", State: "delivered"})
	s.remember("first")
	// Synthetic pressure beyond current engine and outbox limits.
	for i := 1; i < ipc.MaxJobs; i++ {
		if err := s.jobs.Set(ipc.Job{Handle: fmt.Sprintf("active%d", i), State: "running"}); err != nil {
			t.Fatal(err)
		}
	}
	ev := ts.Event{ID: "incoming", PeerID: "other", Type: "offer", Kind: "link"}
	s.incomingEvent(ev)
	if _, ok := s.jobs.Get("first"); ok {
		t.Error("completed job retained")
	}
	if _, ok := s.jobs.Get("active1"); !ok {
		t.Error("evicted active job")
	}
	if status, ok := s.jobs.Get(ev.ID); !ok || status.State != "offer" || s.in.offers[ev.ID].ID != ev.ID {
		t.Fatal("lost offer", status)
	}
}

func TestControllerTakesPriority(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	reader, ended, err := attach(t, s, f.reader, f.server)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	c, _, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("observer still connected")
	}
	if got := call(t, c, 1, `"method":"storage"`); got.Code != "ok" {
		t.Fatal(got)
	}
}

func TestObserverCapacity(t *testing.T) {
	f := makeFixture(t)
	f.cfg.IPC.AllowObservers = true
	observers := []tls.Certificate{f.reader}
	for len(observers) < 9 {
		cert := identity(t)
		f.cfg.IPC.Clients[ts.Fingerprint(cert)] = Observe
		observers = append(observers, cert)
	}
	s := f.service(t)
	add := func(cert tls.Certificate, expected bool) {
		t.Helper()
		c, ended, err := attach(t, s, cert, f.server)
		if expected {
			if err != nil {
				t.Fatal(err)
			}
			// Wait for the server to finish the handshake and release its slot.
			if got := call(t, c, 1, `"method":"storage"`); got.Code != "ok" {
				t.Fatal(got)
			}
		} else if err == nil || !errors.Is(<-ended, ts.ErrBusy) {
			t.Fatal("expected observer limit")
		}
	}
	add(f.reader, true)
	add(f.reader, true)
	add(f.reader, false)
	for i := 2; i < 15; i++ {
		add(observers[i/2], true)
	}
	add(observers[8], false)
	add(f.client, true)
	if len(s.auth.slots) != 0 {
		t.Fatal("active sessions consume handshake slots")
	}
}
