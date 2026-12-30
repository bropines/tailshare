package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	x "github.com/bropines/tailshare/extensions"
)

func TestControlGrants(t *testing.T) {
	s := &guiSession{pins: &pinStore{pins: map[string]string{"phone": strings.Repeat("a", 64)}}}
	for _, tc := range []struct{ group, tools string }{
		{"", ""}, {"send", "file link peers text"}, {"receive", "accept offers reject"}, {"manage", "cancel list pause resume"},
	} {
		options := map[string]string{}
		if tc.group != "" {
			options[tc.group] = "1"
		}
		b := newControls(s, options, nil)
		reg := x.New(b.consent)
		if err := b.register(reg, "agent"); err != nil {
			t.Fatal(err)
		}
		if tc.group == "" {
			continue
		}
		tools, err := reg.Bind("agent").List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, tool := range tools {
			got = append(got, strings.TrimPrefix(tool.ID, "transfer."))
		}
		if strings.Join(got, " ") != tc.tools {
			t.Fatal(tc.group, got)
		}
	}
	for _, opts := range []map[string]string{{"send": "true"}, {"admin": "1"}} {
		if newControls(s, opts, nil).register(x.New(nil), "agent") == nil {
			t.Fatal("invalid grant")
		}
	}
}

func TestControlConsentAndQueue(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	dir := t.TempDir()
	from, err := ts.LoadIdentity(filepath.Join(dir, "from.pem"))
	if err != nil {
		t.Fatal(err)
	}
	to, err := ts.LoadIdentity(filepath.Join(dir, "to.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pin := ts.Fingerprint(to)
	s := &guiSession{ctx: ctx, pins: &pinStore{pins: map[string]string{"phone": pin}}}
	b := newControls(s, map[string]string{"send": "1", "manage": "1"}, nil)
	reg := x.New(b.consent)
	if err := b.register(reg, "agent"); err != nil {
		t.Fatal(err)
	}
	backend := reg.Bind("agent")
	q := &scheduler{}
	defer q.cancelAll()
	var last uiMsg
	v := controlView{s: s, q: q, inbox: &guiInbox{}, write: func(m uiMsg) { last = m }, dispatch: func(c uiCommand) error {
		switch c.Cmd {
		case "file", "send", "text":
			j := job{id: c.ID, cmd: c.Cmd, pin: c.FP, value: c.Value}
			if c.Cmd == "file" {
				fi, e := regularFile(c.Value)
				if e != nil {
					return e
				}
				j.source = fi
			}
			q.pending = append(q.pending, j)
		case "pause", "cancel":
			q.get(c.ID).cancel()
		case "resume":
			return q.retryFailure(c.ID, s.pins)
		default:
			t.Fatalf("unexpected command %q", c.Cmd)
		}
		return nil
	}}
	call := func(tool, args string, approve func(uiMsg) uiCommand) controlResult {
		t.Helper()
		done := make(chan controlResult, 1)
		go func() {
			d, e := backend.Call(ctx, "transfer."+tool, 1, json.RawMessage(args))
			done <- controlResult{d, e}
		}()
		for {
			select {
			case c := <-b.calls:
				last = nil
				b.handle(v, c)
				if last != nil {
					if approve == nil {
						t.Fatalf("unexpected prompt %v", last)
					}
					decision := approve(last)
					decision.ID = last["id"].(string)
					b.decision(decision)
					b.decision(decision)
				}
			case result := <-done:
				return result
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	s.pins.pins["new"] = pin
	if got := call("text", `{"peer":"new","text":"late"}`, nil); got.err == nil {
		t.Fatal("late pairing inherited access")
	}
	delete(s.pins.pins, "new")
	file := filepath.Join(dir, "chosen.bin")
	payload := strings.Repeat("TailShare МСР", 100000)
	if err := os.WriteFile(file, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	allow := func(m uiMsg) uiCommand {
		if m["fp"] != pin || m["peer"] != "phone" {
			t.Fatal(m)
		}
		return uiCommand{Accepted: true, Value: file}
	}
	send := func(tool, args string) string {
		t.Helper()
		got := call(tool, args, allow)
		var r struct {
			ID     string
			Queued bool
		}
		if got.err != nil || json.Unmarshal(got.data, &r) != nil || r.ID == "" || !r.Queued {
			t.Fatal(tool, got.err, string(got.data))
		}
		return r.ID
	}
	idarg := func(id string) string { return fmt.Sprintf(`{"id":%q}`, id) }
	id := send("link", `{"peer":"phone","url":"https://example.org"}`)
	if q.pending[0].value != "https://example.org" {
		t.Fatal("picker value changed link")
	}
	if got := call("cancel", idarg(id), allow); got.err != nil || len(q.pending) != 0 {
		t.Fatal(got.err)
	}
	fileID := send("file", `{"peer":"phone"}`)
	a := q.next(ctx)
	if a.tag != fileID || a.value != file {
		t.Fatal("wrong file ticket")
	}
	if got := call("pause", idarg(fileID), allow); got.err != nil || a.ctx.Err() == nil {
		t.Fatal("not paused")
	}
	q.finishJob(a)
	q.recordFailure(a, context.Canceled)
	b.finished(jobRow(a.tag, "paused", a.job))
	got := call("list", "{}", nil)
	if got.err != nil || strings.Contains(string(got.data), dir) || strings.Count(string(got.data), fileID) != 1 {
		t.Fatal(string(got.data), got.err)
	}
	retryID := send("resume", idarg(fileID))
	a = q.next(ctx)
	if a.tag == fileID || a.tag != retryID || a.value != file {
		t.Fatal("incorrect retry")
	}

	// The approved selection travels through the normal scheduler and SDK.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp4", l.Addr().String())
	}
	identify := func(context.Context, net.Conn) (string, error) { return "desktop", nil }
	events := make(chan ts.Event, 32)
	recv, err := ts.New(ts.Config{Certificate: to, ReceiveDir: filepath.Join(dir, "received"), Identify: identify, Dial: dial, Pin: func(string) string { return ts.Fingerprint(from) }, Event: func(e ts.Event) {
		if e.Type == "offer" || e.Type == "received" {
			events <- e
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	go recv.Serve(l)
	sender, err := ts.New(ts.Config{Certificate: from, ReceiveDir: filepath.Join(dir, "out"), Identify: identify, Dial: dial, Pin: s.pins.get, Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	sent := make(chan error, 1)
	go func() { sent <- a.send(sender, s.pins) }()
	select {
	case e := <-events:
		if e.Type != "offer" || recv.Accept(e.ID) != nil {
			t.Fatal(e.Type)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = <-sent; err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		data, err := os.ReadFile(e.Path)
		if e.Type != "received" || err != nil || string(data) != payload {
			t.Fatal("delivery mismatch", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	q.finishJob(a)
	got = call("text", `{"peer":"phone","text":"do not send"}`, func(m uiMsg) uiCommand {
		delete(s.pins.pins, "phone")
		return allow(m)
	})
	if !errors.Is(got.err, x.ErrDenied) || len(q.pending) > 0 {
		t.Fatal("revoked pin used")
	}
}

func TestControlPaging(t *testing.T) {
	rows := make([]transferRow, 33)
	for i := range rows {
		rows[i] = transferRow{ID: fmt.Sprint(i), Name: strings.Repeat("я", 200), detail: "private"}
	}
	for n := 0; n < len(rows); {
		r := page(rows, int64(n))
		var out struct {
			Items []transferRow
			Next  int
		}
		if r.err != nil || len(r.data) > x.MaxBytes || strings.Contains(string(r.data), "private") || json.Unmarshal(r.data, &out) != nil || len(out.Items) == 0 {
			t.Fatal(r.err)
		}
		n += len(out.Items)
		if n < len(rows) && out.Next != n {
			t.Fatal(n, out.Next)
		}
	}
	if page(rows, -1).err == nil || page(rows, 34).err == nil {
		t.Fatal("bounds")
	}
}
