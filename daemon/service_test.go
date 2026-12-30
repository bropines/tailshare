package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func identity(t *testing.T) tls.Certificate {
	t.Helper()
	c, err := ts.LoadIdentity(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type fixture struct {
	server, client, reader, peer tls.Certificate
	cfg                          Config
	events                       chan ts.Event
	recv                         *ts.Engine
}

func makeFixture(t *testing.T) *fixture { return makeReceiverFixture(t, nil) }
func makeReceiverFixture(t *testing.T, budget *ts.ResourceBudget) *fixture {
	t.Helper()
	f := &fixture{server: identity(t), client: identity(t), reader: identity(t), peer: identity(t), events: make(chan ts.Event, 32)}
	sender := identity(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dial := func(ctx context.Context, id string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
	}
	identify := func(context.Context, net.Conn) (string, error) { return "other", nil }
	f.recv, err = ts.New(ts.Config{ReceiverFeedback: budget != nil, Resources: budget, Certificate: f.peer, Pin: func(string) string { return ts.Fingerprint(sender) }, Identify: identify, Dial: dial, ReceiveDir: t.TempDir(), Event: func(ev ts.Event) { f.events <- ev }})
	if err != nil {
		t.Fatal(err)
	}
	go f.recv.Serve(ln)
	t.Cleanup(func() { f.recv.Close(); ln.Close() })
	data := filepath.Join(t.TempDir(), "private")
	if err = os.WriteFile(data, []byte("selected"), 0600); err != nil {
		t.Fatal(err)
	}
	f.cfg = Config{Engine: ts.Config{Certificate: sender, Pin: func(string) string { return ts.Fingerprint(f.peer) }, Identify: identify, Dial: dial, Diagnostics: true}, Peers: map[string]string{"phone": "other"}, IPC: &Access{Certificate: f.server, Clients: map[string]Role{ts.Fingerprint(f.client): Control, ts.Fingerprint(f.reader): Observe}}, OutboxDir: filepath.Join(t.TempDir(), "queue"), Quota: 1 << 20, Open: func(_ context.Context, peer, token string) (*os.File, string, error) {
		if token != "picker" || peer != "other" {
			return nil, "", ts.ErrRejected
		}
		file, err := os.Open(data)
		return file, "approved.txt", err
	}}
	return f
}
func (f *fixture) service(t *testing.T) *Service {
	s, err := New(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func attach(t *testing.T, s *Service, client, server tls.Certificate) (net.Conn, <-chan error, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	t.Cleanup(cancel)
	a, b := net.Pipe()
	a.SetDeadline(time.Now().Add(5 * time.Second))
	b.SetDeadline(time.Now().Add(5 * time.Second))
	closed := make(chan error, 1)
	go func() { closed <- s.ServeIPC(ctx, a) }()
	c, err := Authenticate(ctx, b, client, ts.Fingerprint(server))
	if c != nil {
		t.Cleanup(func() { c.Close() })
	}
	return c, closed, err
}

type reply struct {
	Code   string
	Result struct{ Handle, State string }
}

func call(t *testing.T, c net.Conn, id int, args string) reply {
	t.Helper()
	if _, err := fmt.Fprintf(c, "{\"v\":1,\"id\":%d,%s}\n", id, args); err != nil {
		t.Fatal(err)
	}
	var r reply
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

const enqueue = `"method":"host.enqueue","peer":"phone","handle":"picker"`

func TestExclusiveAndRevocation(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	c, closed, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if r := call(t, c, 1, `"method":"storage"`); r.Code != "ok" {
		t.Fatal(r)
	}
	other, refused, _ := attach(t, s, f.client, f.server)
	if err := <-refused; !errors.Is(err, ts.ErrBusy) {
		t.Fatal(err)
	}
	if other != nil {
		other.Close()
	}
	s.Revoke(ts.Fingerprint(f.client))
	<-closed
	if _, err = c.Write([]byte("x")); err == nil {
		t.Fatal("revocation ignored")
	}
	for _, bad := range []tls.Certificate{f.client, f.peer, identity(t)} {
		_, end, _ := attach(t, s, bad, f.server)
		if err := <-end; err == nil {
			t.Fatal("untrusted")
		}
	}
	reader, _, err := attach(t, s, f.reader, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if r := call(t, reader, 1, enqueue); r.Code != "untrusted" {
		t.Fatal(r)
	}
	if _, _, err := attach(t, s, f.client, identity(t)); err == nil {
		t.Fatal("wrong server")
	}
}
func TestNoImplicitIPC(t *testing.T) {
	f := makeFixture(t)
	f.cfg.IPC.Clients[ts.Fingerprint(f.peer)] = Control
	if _, err := New(f.cfg); err != ts.ErrUntrusted {
		t.Fatal(err)
	}
	f.cfg.IPC = nil
	s := f.service(t)
	a, b := net.Pipe()
	defer b.Close()
	if err := s.ServeIPC(context.Background(), a); err != ts.ErrRejected {
		t.Fatal(err)
	}
}
func TestDisconnectMidTransfer(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	s.NotifyNetwork(false)
	go func() { stopped <- s.Run(ctx) }()
	c, closed, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	r := call(t, c, 1, enqueue)
	if r.Code != "ok" || r.Result.Handle == "" {
		t.Fatal(r)
	}
	if j, _ := s.jobs.Get(r.Result.Handle); j.State != "pending" {
		t.Fatal(j)
	}
	s.NotifyNetwork(true)
	select {
	case ev := <-f.events:
		if ev.Type != "offer" {
			t.Fatal(ev)
		}
		c.Close()
		<-closed
		if err := f.recv.Accept(ev.ID); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		select {
		case ev := <-f.events:
			if ev.Type == "progress" {
				continue
			}
			if ev.Type != "received" {
				t.Fatal(ev)
			}
			data, err := os.ReadFile(ev.Path)
			if err != nil || string(data) != "selected" {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		break
	}
	c, _, err = attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; ; i++ {
		res := call(t, c, i, fmt.Sprintf(`"method":"job.get","handle":"%s"`, r.Result.Handle))
		if res.Code != "ok" {
			t.Fatal(res)
		}
		if res.Result.State == "delivered" {
			break
		}
		if i > 100 {
			t.Fatal(res)
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.Close()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}
func TestNoKeyNoCommands(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	a, b := net.Pipe()
	defer b.Close()
	end := make(chan error, 1)
	go func() { end <- s.ServeIPC(context.Background(), a) }()
	b.SetDeadline(time.Now().Add(time.Second))
	go fmt.Fprintf(b, "{\"v\":1,\"id\":1,%s}\n", enqueue)
	var scratch [64]byte
	b.Read(scratch[:])
	b.Close()
	if err := <-end; err == nil {
		t.Fatal("plaintext accepted")
	}
	jobs, err := s.queue.Jobs()
	if err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
}
func TestCancelActiveAndRecoverOnRestart(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	file, name, err := f.cfg.Open(ctx, "other", "picker")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pending, err := s.Enqueue(ctx, "other", file, name, time.Now().Add(50*time.Millisecond), 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = f.service(t)
	stopped := make(chan error, 1)
	go func() { stopped <- s.Run(ctx) }()
	select {
	case ev := <-f.events:
		if ev.Type != "offer" {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = s.Cancel("stranger", pending.ID); err != ts.ErrRejected {
		t.Fatal(err)
	}
	if err = s.Cancel("other", pending.ID); err != nil {
		t.Fatal(err)
	}
	for {
		if j, _ := s.jobs.Get(pending.ID); j.State == "cancelled" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	jobs, err := s.queue.Jobs()
	if err != nil || len(jobs) != 0 {
		t.Fatal(jobs, err)
	}
	s.Close()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}
func TestPausedWake(t *testing.T) {
	f := makeFixture(t)
	s := f.service(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	file, name, err := f.cfg.Open(ctx, "other", "picker")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	p, err := s.Enqueue(ctx, "other", file, name, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Pause("other", p.ID); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = f.service(t)
	if j, ok := s.jobs.Get(p.ID); !ok || j.State != "paused" {
		t.Fatal(j)
	}
	if _, err = s.Review(ctx, "other", p.ID, true); err != nil {
		t.Fatal(err)
	}
	if j, ok := s.jobs.Get(p.ID); !ok || j.State != "pending" {
		t.Fatal(j)
	}
}
func TestIncomingConsentThroughIPC(t *testing.T) {
	f := makeFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	incoming := make(chan ts.Event, 8)
	f.cfg.Engine.Event = func(ev ts.Event) { incoming <- ev }
	var approve atomic.Bool
	f.cfg.Approve = func(_ context.Context, ev ts.Event) bool {
		return ev.PeerID == "other" && ev.Kind == "link" && approve.Load()
	}
	s := f.service(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go s.Engine().Serve(ln)
	from, err := ts.New(ts.Config{Certificate: f.peer, Pin: func(string) string { return ts.Fingerprint(f.cfg.Engine.Certificate) }, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
	}, Identify: f.cfg.Engine.Identify, Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	c, _, err := attach(t, s, f.client, f.server)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- from.SendLink(ctx, "other", "https://example.org/") }()
	var ev ts.Event
	select {
	case ev = <-incoming:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if ev.Type != "offer" {
		t.Fatal(ev)
	}
	if j, ok := s.jobs.Get(ev.ID); !ok || j.State != "offer" || j.Peer != "phone" {
		t.Fatal(j)
	}
	req := fmt.Sprintf(`"method":"host.accept","peer":"phone","handle":"%s"`, ev.ID)
	if r := call(t, c, 1, req); r.Code != "rejected" {
		t.Fatal(r)
	}
	approve.Store(true)
	if r := call(t, c, 2, req); r.Code != "ok" {
		t.Fatal(r)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok := s.jobs.Get(ev.ID); ok {
		t.Fatal("stale offer")
	}
	if r := call(t, c, 3, req); r.Code != "offer" {
		t.Fatal(r)
	}
}
func TestInvalidAliases(t *testing.T) {
	f := makeFixture(t)
	for _, aliases := range []map[string]string{{"x y": "other"}, {"x": "other", "y": "other"}, {"x": ""}} {
		f.cfg.Peers = aliases
		if _, err := New(f.cfg); err != ts.ErrProtocol {
			t.Fatal(aliases, err)
		}
	}
}

func TestApprovalAndHostDecisionAreConsistent(t *testing.T) {
	f := makeFixture(t)
	f.cfg.Approve = func(context.Context, ts.Event) bool { return false }
	f.cfg.Engine.Event = func(ev ts.Event) {
		if ev.Type == "offer" {
			f.events <- ev
		}
	}
	s := f.service(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go s.Engine().Serve(ln)
	from, err := ts.New(ts.Config{Certificate: f.peer, Pin: func(string) string { return ts.Fingerprint(f.cfg.Engine.Certificate) }, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
	}, Identify: f.cfg.Engine.Identify, Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	sent := make(chan error, 1)
	go func() { sent <- from.SendText(ctx, "other", "test") }()
	select {
	case ev := <-f.events:
		if err := s.Engine().Reject(ev.ID); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.jobs.Get(ev.ID); ok {
			t.Fatal("rejected offer persisted")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-sent; err != ts.ErrRejected {
		t.Fatal(err)
	}
}

func TestTCPListenerDenied(t *testing.T) {
	s := makeFixture(t).service(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = s.ListenIPC(ctx, ln); err != ts.ErrRejected {
		t.Fatal(err)
	}
}
