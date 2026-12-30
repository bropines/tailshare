package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bropines/tailshare/extensions"
)

type client struct {
	t *testing.T
	net.Conn
	r *bufio.Reader
}

func connect(t *testing.T, b extensions.Backend) client {
	t.Helper()
	c, s := net.Pipe()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), s, s, b) }()
	t.Cleanup(func() {
		c.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not terminate")
		}
	})
	return client{t, c, bufio.NewReader(c)}
}

func (c client) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c client) expect(line string, want ...string) string {
	c.t.Helper()
	c.send(line)
	got, err := c.r.ReadString('\n')
	if err != nil || !json.Valid([]byte(got)) {
		c.t.Fatalf("%s %v", got, err)
	}
	for _, part := range want {
		if !strings.Contains(got, part) {
			c.t.Fatalf("expected %q in %s", part, got)
		}
	}
	return got
}

const initLine = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"tester","version":"1"}}}`
const listLine = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
const callLine = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"device.status_v2"}}`
const readyLine = `{"jsonrpc":"2.0","method":"notifications/initialized"}`

func (c client) initialize() {
	c.t.Helper()
	c.expect(initLine, `"id":0`, `"protocolVersion":"2025-11-25"`, `"tools":{"listChanged":false}`)
	c.send(readyLine)
}

func grant(t *testing.T, r *extensions.Registry, id string, kind extensions.Kind, handler func(context.Context, extensions.Request) (json.RawMessage, error)) {
	t.Helper()
	err := r.Register(extensions.Capability{ID: id, Kind: kind, Version: 2, Description: "Tool", Permission: "test", Handler: handler})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Grant("agent", id, 2, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestACL(t *testing.T) {
	var approved atomic.Bool
	var calls atomic.Int32
	r := extensions.New(func(_ context.Context, req extensions.Request) bool {
		return req.Principal == "agent" && approved.Load()
	})
	handler := func(context.Context, extensions.Request) (json.RawMessage, error) {
		calls.Add(1)
		return json.RawMessage(`{"ok":true}`), nil
	}
	grant(t, r, "device.status", extensions.Action, handler)
	grant(t, r, "device.other", extensions.Provider, handler)
	c := connect(t, r.Bind("agent"))
	c.expect(`{"id":3,"jsonrpc":"2.0","method":"tools/list"}`, `"code":-32002`)
	c.initialize()
	c.expect(listLine, `"name":"device.status_v2"`, `"additionalProperties":false`)
	c.expect(callLine, `"code":-32602`)
	approved.Store(true)
	c.expect(strings.Replace(callLine, `"id":2`, `"id":"2"`, 1), `"id":"2"`, `"isError":false`, `{\"ok\":true}`)
	r.RevokeGrant("agent", "device.status", 2)
	if got := c.expect(strings.Replace(listLine, `"id":1`, `"id":4`, 1), "device.other_v2"); strings.Contains(got, "status") {
		t.Fatal(got)
	}
	c.expect(strings.Replace(callLine, `"id":2`, `"id":5`, 1), `"code":-32602`)
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

func TestCancellationAndLimits(t *testing.T) {
	entered := make(chan struct{}, maxActive)
	cancelled := make(chan struct{}, maxActive)
	r := extensions.New(nil)
	grant(t, r, "device.status", extensions.Provider, func(ctx context.Context, _ extensions.Request) (json.RawMessage, error) {
		entered <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return nil, ctx.Err()
	})
	c := connect(t, r.Bind("agent"))
	c.initialize()
	for i := range maxActive {
		c.send(strings.Replace(callLine, `"id":2`, fmt.Sprintf(`"id":%d`, i+2), 1))
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("worker did not start")
		}
	}
	c.expect(listLine, `"code":-32000`)
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`)
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop")
	}
	c.expect(`{"id":7,"method":"ping","jsonrpc":"2.0"}`, `"id":7`)
	// EOF must cancel the remaining workers.
}

func TestInput(t *testing.T) {
	c := connect(t, extensions.New(nil).Bind("unknown"))
	c.expect("bad", `"code":-32700`)
	c.expect("[]", `"code":-32600`)
	c.expect(strings.Replace(initLine, version, "2099-01-01", 1), version)
	c.expect(listLine, `"code":-32002`)
	c.send(readyLine)
	c.expect(callLine, `"code":-32603`)
	c.expect(callLine, `"code":-32600`)
	c.expect(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"arguments":{"a":1,"\u0061":2}}}`, `"code":-32600`)
	c.expect(`{"jsonrpc":"2.0","id":null,"method":"ping"}`, `"code":-32600`)
	c.expect(`{"jsonrpc":"2.0","id":"\ud800","method":"ping"}`, `"code":-32600`)
	c.expect(`{"jsonrpc":"2.0","id":9007199254740992,"method":"ping"}`, `"code":-32600`)
	c.expect(`{"jsonrpc":"2.0","id":4,"method":"host.enqueue"}`, `"code":-32601`)
	c.expect(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"device.status_v2","principal":"admin"}}`, `"code":-32602`)
}

func TestIO(t *testing.T) {
	b := extensions.New(nil).Bind("unknown")
	for line, want := range map[string]error{strings.Repeat("x", maxInput): bufio.ErrBufferFull, initLine: io.ErrUnexpectedEOF} {
		err := Serve(context.Background(), io.NopCloser(strings.NewReader(line)), io.Discard, b)
		if !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, s := net.Pipe()
	defer c.Close()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, s, s, b) }()
	if _, err := fmt.Fprintln(c, initLine); err != nil {
		t.Fatal(err)
	}
	// Simulate a client that never reads stdout.
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked output")
	}
}

func TestRedirectedStdout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stdout.jsonl")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err = Serve(t.Context(), io.NopCloser(strings.NewReader(initLine+"\n")), out, extensions.New(nil).Bind("test")); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	line, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(line), version) {
		t.Fatal(err, string(line))
	}
}

type unsafeBackend struct {
	extensions.Backend
	fail func() (json.RawMessage, error)
}

func (b unsafeBackend) Call(context.Context, string, int, json.RawMessage) (json.RawMessage, error) {
	return b.fail()
}

func TestRedaction(t *testing.T) {
	r := extensions.New(nil)
	grant(t, r, "device.status", extensions.Event, nil)
	for _, item := range []struct {
		fail func() (json.RawMessage, error)
		want string
	}{
		{func() (json.RawMessage, error) { panic("private") }, `"code":-32603`},
		{func() (json.RawMessage, error) { return nil, errors.New("private") }, `"isError":true`},
		{func() (json.RawMessage, error) { return json.RawMessage("private"), nil }, `"code":-32603`},
		{func() (json.RawMessage, error) { return nil, extensions.ErrInvalid }, `"isError":true`},
		{func() (json.RawMessage, error) { return nil, extensions.ErrBusy }, `"isError":true`},
	} {
		c := connect(t, unsafeBackend{r.Bind("agent"), item.fail})
		c.initialize()
		if got := c.expect(callLine, item.want); strings.Contains(got, "private") {
			t.Fatal(got)
		}
	}
}

func FuzzRequest(f *testing.F) {
	for _, line := range []string{initLine, readyLine, listLine, callLine, `{"jsonrpc":"2.0","id":null,"id":2}`, "[]", " "} {
		f.Add(line)
	}
	f.Fuzz(func(t *testing.T, line string) {
		if len(line) > maxInput {
			return
		}
		r, fault := decode([]byte(line))
		if fault == nil && r.method == "" {
			t.Fatal("empty method")
		}
	})
}

func TestExpiredOutput(t *testing.T) {
	var out strings.Builder
	s := &server{ctx: t.Context(), out: &out}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	s.respond(expired, 1, "stale", nil)
	if strings.Contains(out.String(), "stale") || !strings.Contains(out.String(), `"code":-32603`) {
		t.Fatal(out.String())
	}
}
