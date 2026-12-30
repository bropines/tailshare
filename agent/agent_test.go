package agent

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
	x "github.com/bropines/tailshare/extensions"
)

func TestPeerTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	key := func(name string) tls.Certificate {
		c, err := ts.LoadIdentity(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, b := key("a"), key("b")
	remotePin := ts.Fingerprint(b)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp4", l.Addr().String())
	}
	events := make(chan ts.Event, 16)
	recv, err := ts.New(ts.Config{Certificate: b, Pin: func(string) string { return ts.Fingerprint(a) }, Identify: func(context.Context, net.Conn) (string, error) { return "sender", nil }, Dial: dial, Event: func(e ts.Event) { events <- e }})
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	go recv.Serve(l)
	service, err := daemon.New(daemon.Config{Peers: map[string]string{"phone": "stable"}, OutboxDir: filepath.Join(dir, "queue"), Quota: 1 << 20, Engine: ts.Config{Certificate: a, Pin: func(string) string { return remotePin }, Dial: dial, Identify: func(context.Context, net.Conn) (string, error) { return "", net.ErrClosed }}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	for _, bad := range []string{"unknown", "Phone", strings.Repeat("x", 50)} {
		if _, err := ForPeer(service, bad); err == nil {
			t.Fatal(bad)
		}
	}
	p, err := ForPeer(service, "phone")
	if err != nil {
		t.Fatal(err)
	}
	approved := false
	r := x.New(func(ctx context.Context, q x.Request) bool { return approved && q.Principal == "agent1" })
	path := filepath.Join(dir, "share")
	if err = os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	opened := 0
	selection := func(_ context.Context, principal, peer, token string) (*os.File, string, error) {
		opened++
		if principal != "agent1" || peer != "stable" || token != "abcdef1234567890" {
			return nil, "", ts.ErrRejected
		}
		f, err := os.Open(path)
		return f, "hello.txt", err
	}
	for _, c := range []x.Capability{p.SendText(), p.SendLink(), p.Probe(), p.DriveList(), p.DrivePreview(), p.Enqueue(selection)} {
		if err = r.Register(c); err != nil {
			t.Fatal(c.ID, err)
		}
		if err = r.Grant("agent1", c.ID, 1, c.Permission); err != nil {
			t.Fatal(c.ID, err)
		}
	}
	records := make(chan Record, 20)
	client := audited{r.Bind("agent1"), "agent1", func(ev Record) { records <- ev }}
	call := func(id, args string) (json.RawMessage, error) {
		return client.Call(ctx, id+".phone", 1, json.RawMessage(args))
	}
	if _, err := call("send.text", `{"text":"private"}`); err == nil {
		t.Fatal("no consent")
	}
	if ev := <-records; ev.Success || ev.ID != "send.text.phone" {
		t.Fatal(ev)
	}
	approved = true
	if _, err = call("peer.probe", "{}"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ id, args, want string }{
		{"send.text", `{"text":"hello"}`, "hello"},
		{"send.link", `{"url":"https://example.org/"}`, "https://example.org/"},
	} {
		done := make(chan error, 1)
		go func() { _, err := call(test.id, test.args); done <- err }()
		select {
		case ev := <-events:
			if ev.Type != "offer" || recv.Accept(ev.ID) != nil {
				t.Fatal(ev)
			}
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case ev := <-events:
			if ev.Type != "received" || ev.Text+ev.URL != test.want {
				t.Fatal(ev)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err = recv.PublishDrive(ctx, "sender", ts.Fingerprint(a), []ts.Item{{Path: path, Name: "test.txt"}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	page, err := call("drive.list", "{}")
	var rows struct{ Entries []ts.DriveEntry }
	if err != nil || json.Unmarshal(page, &rows) != nil || len(rows.Entries) != 1 {
		t.Fatal(string(page), err)
	}
	args := `{"file":"` + rows.Entries[0].ID + `"}`
	data, err := call("drive.preview", args)
	if err != nil || !strings.Contains(string(data), base64.StdEncoding.EncodeToString([]byte("hello"))) {
		t.Fatal(string(data), err)
	}
	recv.StopDrive()
	if _, err = call("drive.preview", args); err == nil {
		t.Fatal("expired publication")
	}
	if _, err = call("outbox.enqueue", `{"selection":"/tmp/path/notallowed"}`); err == nil || opened != 0 {
		t.Fatal("path reached selection hook")
	}
	if _, err = call("outbox.enqueue", `{"selection":"abcdef1234567890"}`); err != nil || opened != 1 {
		t.Fatal(err)
	}
	remotePin = ts.Fingerprint(a)
	if _, err = call("peer.probe", "{}"); err != x.ErrDenied {
		t.Fatal("stale pin", err)
	}
}
