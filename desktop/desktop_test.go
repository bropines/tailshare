package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bropines/tailshare"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

type fakeAPI struct {
	s    *ipnstate.Status
	who  *tailcfg.Node
	last atomic.Value
}

func (a *fakeAPI) Status(context.Context) (*ipnstate.Status, error) { return a.s, nil }
func (a *fakeAPI) WhoIsProto(_ context.Context, proto, addr string) (*apitype.WhoIsResponse, error) {
	a.last.Store(proto + " " + addr)
	return &apitype.WhoIsResponse{Node: a.who}, nil
}

func testNetwork(t *testing.T) (network, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{
		s: &ipnstate.Status{
			BackendState: "Running", CurrentTailnet: &ipnstate.TailnetStatus{StableID: "testnet"},
			Self: &ipnstate.PeerStatus{ID: "self", TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}},
			Peer: map[key.NodePublic]*ipnstate.PeerStatus{{}: {ID: "phone", HostName: "host\x1b[0m", TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.11")}}},
		},
		who: &tailcfg.Node{StableID: "phone"},
	}
	profile, ip, err := current(api.s)
	if err != nil {
		t.Fatal(err)
	}
	return network{api, profile, ip}, api
}

type from string

func (c from) addr() net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(string(c))) }

type inbound struct {
	net.Conn
	from from
}

func (c inbound) RemoteAddr() net.Addr { return c.from.addr() }

func TestWhoIs(t *testing.T) {
	n, api := testNetwork(t)
	ctx := context.Background()
	c := inbound{from: "100.64.0.11:54321"}
	if id, err := n.identify(ctx, c); err != nil || id != "phone" || api.last.Load() != "tcp 100.64.0.11:54321" {
		t.Fatalf("id=%q err=%v query=%s", id, err, api.last.Load())
	}
	if _, err := n.identify(ctx, inbound{from: "100.64.0.12:54321"}); err == nil {
		t.Fatal("mismatched address accepted")
	}
	api.who.Expired = true
	if _, err := n.identify(ctx, c); err == nil {
		t.Fatal("expired peer accepted")
	}
	api.who = nil
	if _, err := n.identify(ctx, c); err == nil {
		t.Fatal("missing peer accepted")
	}
	api.who = &tailcfg.Node{StableID: "phone", UnsignedPeerAPIOnly: true}
	if _, err := n.identify(ctx, c); err == nil {
		t.Fatal("restricted peer accepted")
	}
}

func TestProfileIsolation(t *testing.T) {
	n, api := testNetwork(t)
	for _, change := range []func(*ipnstate.Status){
		func(s *ipnstate.Status) { s.BackendState = "Stopped" },
		func(s *ipnstate.Status) { s.CurrentTailnet.StableID = "new" },
		func(s *ipnstate.Status) { s.Self.ID = "new" },
		func(s *ipnstate.Status) { s.Self.UserID = 42 },
		func(s *ipnstate.Status) { s.Self.TailscaleIPs = nil },
		func(s *ipnstate.Status) { s.Self.TailscaleIPs = []netip.Addr{netip.IPv4Unspecified()} },
		func(s *ipnstate.Status) { s.Self.TailscaleIPs = []netip.Addr{netip.MustParseAddr("100.64.0.12")} },
	} {
		_, other := testNetwork(t)
		api.s = other.s
		change(api.s)
		if _, err := n.status(context.Background()); err == nil {
			t.Fatal("changed profile accepted")
		}
	}
}

func TestConsolePinWorkflow(t *testing.T) {
	dir := t.TempDir()
	pins, err := openPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := testNetwork(t)
	out := new(bytes.Buffer)
	c := &console{network: n, out: out, pins: pins}
	command := func(s string) (bool, error) { return c.command(context.Background(), strings.Fields(s)) }
	if _, err = command("peers"); err != nil || strings.Contains(out.String(), "\x1b") {
		t.Fatalf("unsafe output %q", out.String())
	}
	if _, err = command("send phone https://example.org"); !errors.Is(err, tailshare.ErrUntrusted) {
		t.Fatal(err)
	}
	good := strings.Repeat("AB", 32)
	for _, bad := range []string{"pin unknown " + good, "pin phone short", "pin phone " + strings.Repeat("x", 64)} {
		if _, err := command(bad); err == nil {
			t.Fatalf("invalid command accepted %q", bad)
		}
	}
	if _, err = command("pin phone " + good); err != nil {
		t.Fatal(err)
	}
	reopened, err := openPins(dir)
	if err != nil || reopened.get("phone") != strings.ToLower(good) {
		t.Fatalf("pin failed after reload %v", err)
	}
	if _, err = command("pin phone " + strings.Repeat("00", 32)); err == nil {
		t.Fatal("changed fingerprint accepted")
	}
	if stop, err := command("unpin phone"); err != nil || !stop {
		t.Fatal("revocation must close active sessions")
	}
	reopened, err = openPins(dir)
	if err != nil || reopened.get("phone") != "" {
		t.Fatal("revocation lost after reload")
	}
	if err = os.WriteFile(filepath.Join(dir, "pins.json"), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = openPins(dir); err == nil {
		t.Fatal("corrupt store silently accepted")
	}
}

func TestConsoleLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n, _ := testNetwork(t)
	makeSide := func() (*console, chan tailshare.Event, net.Listener, string) {
		dir := t.TempDir()
		cert, err := tailshare.LoadIdentity(filepath.Join(dir, "cert"))
		if err != nil {
			t.Fatal(err)
		}
		pins, err := openPins(dir)
		if err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		c := &console{network: n, notify: func(string) {}, out: new(bytes.Buffer), pins: pins, result: make(chan result, 5)}
		ev := make(chan tailshare.Event, 64)
		c.engine, err = tailshare.New(tailshare.Config{
			MarkFile: markDownload, ReceiveDir: dir, Certificate: cert, Pin: pins.get, Event: func(e tailshare.Event) { ev <- e },
			Dial: func(ctx context.Context, id string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", id)
			},
			Identify: func(context.Context, net.Conn) (string, error) { return "sender", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.engine.Close(); l.Close() })
		go c.engine.Serve(l)
		return c, ev, l, tailshare.Fingerprint(cert)
	}
	a, _, _, afp := makeSide()
	b, ev, l, bfp := makeSide()
	id := l.Addr().String()
	if err := a.pins.update(id, bfp); err != nil {
		t.Fatal(err)
	}
	if err := b.pins.update("sender", afp); err != nil {
		t.Fatal(err)
	}
	link := "https://example.org/test"
	if _, err := a.command(ctx, []string{"send", id, link}); err != nil {
		t.Fatal(err)
	}
	next := func() tailshare.Event {
		select {
		case e := <-ev:
			return e
		case <-ctx.Done():
			t.Fatal("timed out")
		}
		return tailshare.Event{}
	}
	offer := next()
	if offer.Type != "offer" || offer.URL != "" {
		t.Fatal("incorrect offer")
	}
	if _, err := b.command(ctx, []string{"accept", offer.ID}); err != nil {
		t.Fatal(err)
	}
	if got := next(); got.Type != "received" || got.URL != link {
		t.Fatal("incorrect receipt")
	}
	select {
	case msg := <-a.result:
		a.finish(ctx, msg)
		if msg.msg != "Delivered." {
			t.Fatal(msg)
		}
	case <-ctx.Done():
		t.Fatal("missing ack")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "hello world.txt")
	image := filepath.Join(dir, "img.png")
	payload := map[string]string{"image": "\x89PNG\r\n\x1a\nexample", "file": "x", "text": "тест  123"}
	for p, v := range map[string]string{file: payload["file"], image: payload["image"]} {
		if err := os.WriteFile(p, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"text", "file", "image", "batch"} {
		lines := map[string]string{
			"text":  "text " + id + " " + payload["text"],
			"file":  "file " + id + " \"" + file + "\"",
			"image": "file " + id + " \"" + image + "\"",
			"batch": "file " + id + " \"" + file + "\" \"" + image + "\"",
		}
		args, err := parseLine(lines[kind])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = a.command(ctx, args); err != nil {
			t.Fatal(err)
		}
		e := next()
		if e.Type != "offer" || e.Kind != kind || e.Text != "" || e.Path != "" {
			t.Fatalf("bad proposal %+v", e)
		}
		if _, err := b.command(ctx, []string{"accept", e.ID}); err != nil {
			t.Fatal(err)
		}
		for e = next(); e.Type == "progress"; e = next() {
		}
		if e.Type != "received" || e.Kind != kind {
			t.Fatalf("bad receipt %+v", e)
		}
		b.onEvent(e)
		if kind == "text" {
			if e.Text != payload["text"] {
				t.Fatal("text changed")
			}
		} else {
			dst := filepath.Join(dir, "out "+kind)
			cmd := []string{"save", e.ID, dst}
			if _, err := b.command(ctx, cmd); err != nil {
				t.Fatal(err)
			}
			if _, err := b.command(ctx, cmd); err == nil {
				t.Fatal("overwrite")
			}
			check := func(path, want string) {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil || string(data) != want {
					t.Fatalf("bad export %s %v", path, err)
				}
			}
			if kind == "batch" {
				if e.Count != 2 {
					t.Fatalf("batch count %d", e.Count)
				}
				check(filepath.Join(dst, filepath.Base(image)), payload["image"])
				check(filepath.Join(dst, filepath.Base(file)), payload["file"])
			} else {
				check(dst, payload[kind])
			}
		}
		select {
		case msg := <-a.result:
			if msg.msg != "Delivered." {
				t.Fatal(msg)
			}
			a.finish(ctx, msg)
		case <-ctx.Done():
			t.Fatal("no ACK")
		}
	}
}

func TestQueuedSourceChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := regularFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	j := job{cmd: "file", source: st, value: path}
	if err = j.send(context.Background(), nil); err == nil {
		t.Fatal("sent changed file")
	}
	for _, line := range []string{"file me \"", "file me \"foo\"bar", "save me \"\""} {
		if _, err := parseLine(line); err == nil {
			t.Fatal("accepted malformed path")
		}
	}
}

func TestQueuedSourceReplacementWithMatchingMetadata(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "queued")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := regularFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if f, _, err := openChecked(path, st); err == nil {
		f.Close()
		t.Fatal("replacement accepted")
	}
}

func TestTextQueueValidation(t *testing.T) {
	for _, bad := range []string{"", "x\x00y", "\xff", strings.Repeat("я", 32769)} {
		if validateText(bad) == nil {
			t.Fatal("invalid clipboard payload accepted")
		}
	}
	if err := validateText(strings.Repeat("я", 32768)); err != nil {
		t.Fatal(err)
	}
}
