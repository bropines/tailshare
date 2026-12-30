package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

const enqueueOnce = enqueue + `,"operation":"0123456789abcdef0123456789abcdef"`

func TestEnqueueLostReply(t *testing.T) {
	f := makeFixture(t)
	f.cfg.IPC.IdempotentEnqueue = true
	f.cfg.IPC.SessionInfo = true
	f.cfg.Peers["second"] = "another"
	var opens atomic.Int32
	open := f.cfg.Open
	f.cfg.Open = func(ctx context.Context, peer, token string) (*os.File, string, error) {
		opens.Add(1)
		if ClientFingerprint(ctx) != ts.Fingerprint(f.client) {
			return nil, "", ts.ErrRejected
		}
		return open(ctx, peer, token)
	}
	s := f.service(t)
	c, closed, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	// net.Pipe blocks the server's reply until the client reads it. Disconnect
	// after commit without consuming any response.
	if _, err = fmt.Fprintf(c, "{\"v\":1,\"id\":1,%s}\n", enqueueOnce); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var id string
	for id == "" {
		items, _ := s.jobs.Snapshot()
		if len(items) > 0 {
			id = items[0].Handle
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no commit")
		}
		time.Sleep(time.Millisecond)
	}
	c.Close()
	<-closed
	s.Close()
	s = f.service(t)
	c, closed, err = attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	check := func(idn int) {
		if got := call(t, c, idn, enqueueOnce); got.Code != "ok" || got.Result.Handle != id {
			t.Fatal(got)
		}
	}
	check(1)
	for i, bad := range []string{strings.Replace(enqueueOnce, "picker", "different", 1), strings.Replace(enqueueOnce, "phone", "second", 1)} {
		if got := call(t, c, i+2, bad); got.Code != "rejected" {
			t.Fatal(got)
		}
	}
	if jobs, err := s.queue.Jobs(); err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	if err = s.Cancel("other", id); err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-closed
	s.Close()
	s = f.service(t)
	c, closed, err = attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	check(1)
	if jobs, err := s.queue.Jobs(); err != nil || len(jobs) != 0 || opens.Load() != 1 {
		t.Fatal(jobs, err, opens.Load())
	}
	b, err := os.ReadFile(filepath.Join(f.cfg.OutboxDir, "queue.json"))
	if err != nil || strings.Contains(string(b), "picker") || strings.Contains(string(b), "0123456789abcdef0123456789abcdef") || strings.Contains(string(b), ts.Fingerprint(f.client)) {
		t.Fatal("raw IPC grant in index or index unreadable", err)
	}
	c.Close()
	<-closed
	s.Close()
	// A different local principal never gets the cached admission. A new
	// operation must be checked against its own host grant.
	f.cfg.IPC.Clients[ts.Fingerprint(f.reader)] = Control
	s = f.service(t)
	c, _, err = attach(t, s, f.reader, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if got := call(t, c, 1, enqueueOnce); got.Code != "rejected" || opens.Load() != 2 {
		t.Fatal(got, opens.Load())
	}
}

func TestSessionInfoRoles(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	c, closed, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(c net.Conn) bool {
		if _, err := fmt.Fprintln(c, `{"v":1,"id":1,"method":"jobs.snapshot"}`); err != nil {
			t.Fatal(err)
		}
		var r struct {
			Code   string
			Result struct{ SessionInfo bool }
		}
		if err := json.NewDecoder(c).Decode(&r); err != nil || r.Code != "ok" {
			t.Fatal(err, r)
		}
		return r.Result.SessionInfo
	}
	if snapshot(c) {
		t.Fatal("advertised by default")
	}
	if r := call(t, c, 2, enqueueOnce); r.Code != "rejected" {
		t.Fatal(r)
	}
	if r := call(t, c, 3, enqueue); r.Code != "ok" {
		t.Fatal(r)
	}
	c.Close()
	<-closed
	s.Close()
	f.cfg.IPC.SessionInfo = true
	f.cfg.IPC.IdempotentEnqueue = true
	s = f.service(t)
	for _, role := range []string{"observe", "control"} {
		cert := f.reader
		if role == "control" {
			cert = f.client
		}
		c, closed, err = attach(t, s, cert, f.server)
		if err != nil || !snapshot(c) {
			t.Fatal("missing advertisement", err)
		}
		if _, err = fmt.Fprintln(c, `{"v":1,"id":2,"method":"session.info"}`); err != nil {
			t.Fatal(err)
		}
		var r struct {
			Code   string
			Result ipc.SessionInfo
		}
		if err = json.NewDecoder(c).Decode(&r); err != nil || r.Code != "ok" {
			t.Fatal(err, r)
		}
		info := r.Result
		if info.Role != role || info.Version != ipc.Version || info.MaxActive != 4 || info.MaxLine != ipc.MaxLine || info.MaxJobs != ipc.MaxJobs || info.IdempotentEnqueue != (role == "control") {
			t.Fatal(info)
		}
		for _, cmd := range []string{"host.enqueue", "host.cancel", "peer.capabilities"} {
			if slices.Contains(info.Methods, cmd) != (role == "control") {
				t.Fatal(info)
			}
		}
		if role == "observe" && call(t, c, 3, enqueueOnce).Code == "ok" {
			t.Fatal("observer admitted")
		}
		c.Close()
		<-closed
	}
}

// Simulate an index that was atomically published but whose directory
// sync failed before the scheduler saw the new job.
func TestEnqueueReplayWakesUnpublishedJob(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	ctx := context.WithValue(context.Background(), clientKey{}, ts.Fingerprint(f.client))
	op := "0123456789abcdef0123456789abcdef"
	job, _, err := s.queue.EnqueueSelection(ctx, ClientFingerprint(ctx), op, "other", "picker", s.cfg.Open)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.enqueueOnce(ctx, "other", "picker", op)
	if err != nil || res.Handle != job.ID {
		t.Fatal(err, res)
	}
	if j, ok := s.jobs.Get(job.ID); !ok || j.State != "pending" {
		t.Fatal("not published", j)
	}
	select {
	case <-s.wake:
	default:
		t.Fatal("scheduler still asleep")
	}
}
