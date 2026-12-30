package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

type stateReply struct {
	Epoch    string
	Revision uint64
	State    ipc.RuntimeState
	Methods  []string
	Items    []ipc.Job
	Changes  []struct {
		State *ipc.RuntimeState
		Job   *ipc.Job
	}
}

func runtimeRequest(t *testing.T, c net.Conn, id int, args string) stateReply {
	t.Helper()
	if _, err := fmt.Fprintf(c, "{\"v\":1,\"id\":%d,%s}\n", id, args); err != nil {
		t.Fatal(err)
	}
	var r struct {
		Code   string
		Result stateReply
	}
	if err := json.NewDecoder(c).Decode(&r); err != nil || r.Code != "ok" {
		t.Fatal(err, r.Code)
	}
	return r.Result
}
func TestRuntimeReplayAndRestart(t *testing.T) {
	f := makeFixture(t)
	f.cfg.IPC.SessionInfo = true
	f.cfg.IPC.AllowObservers = true
	f.cfg.Runtime = &Runtime{History: 8, StartOffline: true, Initial: Settings{Workers: 1, Transport: "tcp"},
		Drive: func(ctx context.Context, peer, handle string, current Settings) (Settings, error) {
			if ClientFingerprint(ctx) != ts.Fingerprint(f.client) || peer != "other" || handle != "share" {
				return Settings{}, ts.ErrRejected
			}
			current.Drive = true
			return current, nil
		}}
	s := f.service(t)
	c, closed, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	obs, _, err := attach(t, s, f.reader, f.server)
	if err != nil {
		t.Fatal(err)
	}
	const drive = `"method":"host.drive","peer":"phone","handle":"share"`
	const snap = `"method":"state.snapshot"`
	const info = `"method":"session.info"`
	ctrl := runtimeRequest(t, c, 1, info)
	observer := runtimeRequest(t, obs, 1, info)
	for _, verb := range []string{"host.drive", "state.watch", "state.snapshot"} {
		if !slices.Contains(ctrl.Methods, verb) || slices.Contains(observer.Methods, verb) {
			t.Fatal(verb)
		}
	}
	if slices.Contains(ctrl.Methods, "host.transport") {
		t.Fatal("unconfigured action")
	}
	if r := call(t, obs, 2, snap); r.Code != "rejected" {
		t.Fatal(r)
	}
	if r := call(t, obs, 3, drive); r.Code != "untrusted" {
		t.Fatal(r)
	}
	p := runtimeRequest(t, c, 2, snap)
	if p.State.Online || p.State.Drive || p.State.Workers != 1 || p.State.WorkerCeiling != 2 || p.State.Running {
		t.Fatal(p)
	}
	watch := fmt.Sprintf(`"method":"state.watch","epoch":"%s","revision":%d`, p.Epoch, p.Revision)
	if r := call(t, obs, 4, watch); r.Code != "rejected" {
		t.Fatal(r)
	}
	if r := call(t, c, 3, drive); r.Code != "ok" {
		t.Fatal(r)
	}
	j := call(t, c, 4, enqueue)
	if j.Code != "ok" {
		t.Fatal(j)
	}
	c.Close()
	<-closed
	if err = s.UpdateSettings(Settings{Workers: 3}); err != ts.ErrProtocol {
		t.Fatal(err)
	}
	if err = s.UpdateSettings(Settings{Workers: 2, Drive: true, MaxStreams: 4, Transport: "quic"}); err != nil {
		t.Fatal(err)
	}
	s.NotifyNetwork(true)
	c, _, err = attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	b := runtimeRequest(t, c, 1, watch)
	if len(b.Changes) != 4 || b.Revision != p.Revision+4 || !b.Changes[0].State.Drive || b.Changes[1].Job.Handle != j.Result.Handle || b.Changes[2].State.ConfigRevision != 3 || b.Changes[3].State.Transport != "quic" || !b.Changes[3].State.Online {
		t.Fatal(b)
	}
	s.Close()
	restarted := f.service(t)
	c, _, err = attach(t, restarted, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if r := call(t, c, 1, watch); r.Code != "expired" {
		t.Fatal(r)
	}
	recovered := runtimeRequest(t, c, 2, snap)
	if recovered.Epoch == p.Epoch || len(recovered.Items) != 1 || recovered.Items[0].Handle != j.Result.Handle || recovered.Items[0].State != "pending" || recovered.State.Online {
		t.Fatal(recovered)
	}
}
func TestRuntimeAdmissionAndWake(t *testing.T) {
	f := makeFixture(t)
	f.cfg.IPC.SessionInfo = true
	f.cfg.Runtime = &Runtime{Initial: Settings{Workers: 1}, StartOffline: true}
	s := f.service(t)
	for range 2 {
		file, name, err := f.cfg.Open(context.Background(), "other", "picker")
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Enqueue(context.Background(), "other", file, name, time.Time{}, 0)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- s.Run(ctx) }()
	s.NotifyResume()
	s.NotifyNetwork(true)
	next := func() {
		select {
		case ev := <-f.events:
			if ev.Type != "offer" {
				t.Fatal(ev)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	next()
	s.mu.Lock()
	n := len(s.active)
	s.mu.Unlock()
	if n != 1 {
		t.Fatal(n)
	}
	if err := s.UpdateSettings(Settings{Workers: 2}); err != nil {
		t.Fatal(err)
	}
	next()
	if err := s.UpdateSettings(Settings{Workers: 1}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	n = len(s.active)
	s.mu.Unlock()
	if n != 2 {
		t.Fatal("running workers interrupted", n)
	}
	s.Close()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
func TestRuntimeDisabledAndRevoked(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	if err := s.UpdateSettings(Settings{}); err != ts.ErrRejected {
		t.Fatal(err)
	}
	s.Close()
	f.cfg.Runtime = &Runtime{}
	if _, err := New(f.cfg); err != ts.ErrProtocol {
		t.Fatal(err)
	}
	f.cfg.IPC.SessionInfo = true
	entered := make(chan struct{})
	left := make(chan struct{})
	f.cfg.Runtime.Transport = func(ctx context.Context, peer, handle string, current Settings) (Settings, error) {
		defer close(left)
		close(entered)
		<-ctx.Done()
		return current, ctx.Err()
	}
	s = f.service(t)
	c, _, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintln(c, `{"v":1,"id":1,"method":"host.transport","peer":"phone","handle":"config"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no callback")
	}
	if err = s.UpdateSettings(Settings{}); err != ts.ErrBusy {
		t.Fatal(err)
	}
	s.Revoke(ts.Fingerprint(f.client))
	select {
	case <-left:
	case <-time.After(2 * time.Second):
		t.Fatal("revocation did not cancel host")
	}
}
