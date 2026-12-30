package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

type reply struct {
	Version int             `json:"v"`
	ID      uint64          `json:"id"`
	Code    string          `json:"code"`
	Result  json.RawMessage `json:"result"`
}
type client struct {
	t *testing.T
	net.Conn
	r      *bufio.Reader
	done   chan error
	cancel context.CancelFunc
}

func start(t *testing.T, cfg Config) *client {
	t.Helper()
	a, b := net.Pipe()
	a.SetDeadline(time.Now().Add(5 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	c := &client{t, a, bufio.NewReader(a), make(chan error, 1), cancel}
	go func() { defer close(c.done); c.done <- Serve(ctx, b, cfg) }()
	t.Cleanup(func() {
		cancel()
		a.Close()
		select {
		case <-c.done:
		case <-time.After(2 * time.Second):
			t.Error("Serve did not terminate")
		}
	})
	return c
}

func (c *client) send(body string) {
	c.t.Helper()
	if _, err := io.WriteString(c.Conn, body+"\n"); err != nil {
		c.t.Fatal(err)
	}
}
func (c *client) read() reply {
	c.t.Helper()
	line, err := c.r.ReadBytes('\n')
	var r reply
	if err != nil || len(line) > MaxLine || json.Unmarshal(line, &r) != nil || r.Version != 1 || r.ID == 0 || r.Code == "" {
		c.t.Fatalf("invalid response %q (%v)", line, err)
	}
	return r
}
func (c *client) call(body, code string) json.RawMessage {
	c.t.Helper()
	c.send(body)
	resp := c.read()
	if resp.Code != code || code != "ok" && len(resp.Result) > 0 {
		c.t.Fatal(resp.Code, string(resp.Result))
	}
	return resp.Result
}

func TestDispatchCancellationAndBound(t *testing.T) {
	started := make(chan struct{})
	c := start(t, Config{MaxActive: 1, Peers: map[string]string{"phone": "node-id"},
		Host: map[string]Handler{
			"hold": func(ctx context.Context, peer, handle string) (Result, error) {
				if peer != "node-id" || handle != "abc" {
					t.Error(peer, handle)
				}
				close(started)
				<-ctx.Done()
				return Result{}, ctx.Err()
			},
		}})
	c.send(`{"v":1,"id":1,"method":"host.hold","peer":"phone","handle":"abc"}`)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no handler")
	}
	c.call(`{"v":1,"id":2,"method":"resources"}`, "busy")
	c.send(`{"v":1,"id":3,"method":"cancel","target":1}`)
	a, b := c.read(), c.read()
	if a.ID > b.ID {
		a, b = b, a
	}
	if a.ID != 1 || a.Code != "cancelled" || b.ID != 3 || string(b.Result) != `{"requested":true}` {
		t.Fatal(a, b)
	}
	if string(c.call(`{"v":1,"id":4,"method":"cancel","target":1}`, "ok")) != `{"requested":false}` {
		t.Fatal("cancelled completed handler")
	}
}

func TestMalformedEnvelope(t *testing.T) {
	for _, s := range []string{
		`{"v":1,"id":1,"method":"host.open","peer":"a","handle":"../any"}`,
		`{"v":1,"id":1,"method":"host.open","peer":"a","handle":"abc","path":"secret"}`,
		`{"v":1,"id":1,"method":"resources","method":"storage"}`,
		`{"v":1,"id":1,"method":"resources","i\u0064":2}`,
		`{"v":1,"id":1,"Method":"resources"}`,
		`{"v":1,"id":1,"method":"peer.capabilities","peer":null}`,
		`{"v":2,"id":1,"method":"resources"}`,
		`{"v":1,"id":1e0,"method":"resources"}`,
		`{"v":1,"id":9007199254740992,"method":"resources"}`,
		`{"v":1,"id":1,"method":"resources"}{}`,
		`{"v":1,"id":1,"method":"cancel","target":1}`,
		`{"v":1,"id":1,"method":"jobs.watch","target":3}`,
		strings.Repeat("[", MaxLine-1),
	} {
		c := start(t, Config{})
		c.send(s)
		if err := <-c.done; err != ts.ErrProtocol {
			t.Fatalf("accepted %q %v", s, err)
		}
	}
	c := start(t, Config{})
	c.call(`{"v":1,"id":4,"method":"resources"}`, "rejected")
	c.send(`{"v":1,"id":4,"method":"storage"}`)
	if err := <-c.done; err != ts.ErrProtocol {
		t.Fatal(err)
	}
}

func TestPrivateHandles(t *testing.T) {
	c := start(t, Config{MaxActive: 1, Peers: map[string]string{"alias": "private-id"}, Host: map[string]Handler{
		"open": func(ctx context.Context, p, h string) (Result, error) {
			if p != "private-id" {
				t.Error(p)
			}
			if h == "known" {
				return Result{Handle: "job_9", Count: 1}, nil
			}
			if h == "leak" {
				return Result{Handle: "/secret/path"}, nil
			}
			return Result{}, errors.New("private host error")
		},
	}})
	c.call(`{"v":1,"id":1,"method":"host.open","peer":"unknown","handle":"known"}`, "untrusted")
	c.call(`{"v":1,"id":2,"method":"host.other","peer":"alias","handle":"known"}`, "rejected")
	c.call(`{"v":1,"id":3,"method":"host.open","peer":"alias","handle":"leak"}`, "protocol")
	c.call(`{"v":1,"id":4,"method":"host.open","peer":"alias","handle":"unknown"}`, "unknown")
	got := c.call(`{"v":1,"id":5,"method":"host.open","peer":"alias","handle":"known"}`, "ok")
	if string(got) != `{"handle":"job_9","count":1}` {
		t.Fatal(string(got))
	}
}

func TestIPCReadOnly(t *testing.T) {
	cert, err := ts.LoadIdentity(filepath.Join(t.TempDir(), "identity"))
	if err != nil {
		t.Fatal(err)
	}
	sdk, err := ts.New(ts.Config{
		Certificate: cert, ReceiveDir: t.TempDir(), Event: func(ts.Event) {},
		Pin:      func(string) string { return ts.Fingerprint(cert) },
		Identify: func(context.Context, net.Conn) (string, error) { return "peer", nil },
		Dial: func(ctx context.Context, id string) (net.Conn, error) {
			if id != "trusted" {
				t.Error(id)
			}
			return nil, ts.ErrUntrusted
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sdk.Close()
	var d Diagnostics
	d.Observe("task", ts.Event{Type: "progress", Outgoing: true, Text: "secret", PeerID: "secret", Path: "secret", Window: 3, Diagnostics: &ts.TransferDiagnostics{Hash: time.Second}})
	c := start(t, Config{Engine: sdk, Peers: map[string]string{"phone": "trusted"}, Resources: &ts.ResourceBudget{}, Diagnostics: &d})
	if got := string(c.call(`{"v":1,"id":1,"method":"diagnostics","handle":"task"}`, "ok")); !strings.Contains(got, `"Stage":"hash"`) || strings.Contains(got, "secret") {
		t.Fatal(got)
	}
	c.call(`{"v":1,"id":2,"method":"diagnostics","handle":"missing"}`, "offer")
	if got := string(c.call(`{"v":1,"id":3,"method":"storage"}`, "ok")); !strings.Contains(got, `"Enabled":true`) || strings.Contains(got, "/") {
		t.Fatal(got)
	}
	c.call(`{"v":1,"id":4,"method":"resources"}`, "ok")
	c.call(`{"v":1,"id":5,"method":"peer.capabilities","peer":"phone"}`, "untrusted")
}

func TestJobsReconnectWatchAndPagination(t *testing.T) {
	var jobs Jobs
	cfg := Config{Jobs: &jobs, MaxActive: 1}
	for i := range 512 {
		key := fmt.Sprintf("%064d", i)
		if err := jobs.Set(Job{Handle: key, State: strings.Repeat("S", 64), Code: strings.Repeat("C", 64), Done: math.MaxInt64, Total: math.MaxInt64, BytesPerSecond: math.MaxInt64, Window: math.MaxInt, Retries: math.MaxInt}); err != nil {
			t.Fatal(err)
		}
	}
	if err := jobs.Set(Job{Handle: "extra", State: "queued"}); err != ts.ErrBusy {
		t.Fatal(err)
	}
	c := start(t, cfg)
	var first page
	if err := json.Unmarshal(c.call(`{"v":1,"id":1,"method":"jobs.snapshot"}`, "ok"), &first); err != nil || first.Next != 8 || len(first.Items) != 8 || first.Revision != 512 {
		t.Fatal(first, err)
	}
	c.send(`{"v":1,"id":2,"method":"jobs.watch","revision":512}`)
	c.call(`{"v":1,"id":3,"method":"jobs.watch","revision":512}`, "busy")
	c.call(`{"v":1,"id":4,"method":"resources"}`, "rejected")
	key := fmt.Sprintf("%064d", 8)
	if err := jobs.Set(Job{Handle: key, State: "running"}); err != nil {
		t.Fatal(err)
	}
	if r := c.read(); r.ID != 2 || r.Code != "ok" || string(r.Result) != `{"revision":513}` {
		t.Fatal(r)
	}
	var next page
	if err := json.Unmarshal(c.call(`{"v":1,"id":5,"method":"jobs.snapshot","offset":8,"revision":512}`, "ok"), &next); err != nil || next.Items[0].Handle != key || next.Items[0].State == "running" {
		t.Fatal(next, err)
	}
	c.Close()
	if err := <-c.done; err != nil {
		t.Fatal(err)
	}
	jobs.Observe(key, ts.Event{Type: "progress", Done: 9, Total: 10})
	if err := jobs.Set(Job{Handle: key, State: "delivered", Done: 10, Total: 10}); err != nil {
		t.Fatal(err)
	}
	jobs.Observe(key, ts.Event{Type: "progress", Done: 1, Total: 10})
	c = start(t, cfg)
	c.call(`{"v":1,"id":1,"method":"jobs.snapshot","offset":8,"revision":512}`, "expired")
	got := c.call(fmt.Sprintf(`{"v":1,"id":2,"method":"job.get","handle":%q}`, key), "ok")
	if !strings.Contains(string(got), `"State":"delivered"`) {
		t.Fatal(string(got))
	}
	c.call(`{"v":1,"id":3,"method":"jobs.watch","revision":512}`, "ok")
	if err := jobs.Remove(key); err != nil {
		t.Fatal(err)
	}
	c.call(fmt.Sprintf(`{"v":1,"id":4,"method":"job.get","handle":%q}`, key), "offer")
}

func TestJobsObserveConcurrent(t *testing.T) {
	var jobs Jobs
	var d Diagnostics
	if err := jobs.Set(Job{Handle: "a", State: "running"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range 100 {
				ev := ts.Event{Type: "progress", Outgoing: true, Done: int64(k), Total: 100, Diagnostics: &ts.TransferDiagnostics{}}
				jobs.Observe("a", ev)
				d.Observe(fmt.Sprint(i), ev)
				d.lookup("2")
				jobs.Snapshot()
			}
		}()
	}
	if err := jobs.Set(Job{Handle: "a", State: "cancelled"}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if j, _ := jobs.Get("a"); j.State != "cancelled" {
		t.Fatal(j)
	}
}

func TestShutdownInterruptsBlockedWriter(t *testing.T) {
	c := start(t, Config{Resources: &ts.ResourceBudget{}})
	c.send(`{"v":1,"id":1,"method":"resources"}`)
	c.cancel()
	select {
	case err := <-c.done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked")
	}
}

func TestHostTimeoutIndependent(t *testing.T) {
	c := start(t, Config{Timeout: time.Second, HostTimeout: time.Minute, Peers: map[string]string{"p": "peer"}, Host: map[string]Handler{
		"deadline": func(ctx context.Context, p, h string) (Result, error) {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < 30*time.Second {
				t.Error("short default timeout applied to host")
			}
			return Result{}, nil
		},
	}})
	c.call(`{"v":1,"id":1,"method":"host.deadline","peer":"p","handle":"file01"}`, "ok")
}

func TestSessionExtensions(t *testing.T) {
	const op = `"operation":"0123456789abcdef0123456789abcdef"`
	for _, raw := range []string{
		`{"v":1,"id":1,"method":"session.info","handle":"s"}`,
		`{"v":1,"id":1,"method":"host.cancel","peer":"a","handle":"s",` + op + `}`,
		`{"v":1,"id":1,"method":"host.enqueue","peer":"a","handle":"s","operation":"bad"}`,
		`{"v":1,"id":1,"method":"host.enqueue","peer":"a","handle":"s",` + op + `,` + op + `}`,
	} {
		if _, ok := decode([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
	c := start(t, Config{Jobs: &Jobs{}})
	c.call(`{"v":1,"id":1,"method":"session.info"}`, "rejected")
	if b := c.call(`{"v":1,"id":2,"method":"jobs.snapshot"}`, "ok"); strings.Contains(string(b), "sessionInfo") {
		t.Fatal(string(b))
	}
}
