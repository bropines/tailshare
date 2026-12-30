package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bropines/tailshare"
)

func toolSession(t *testing.T) *guiSession {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	n, _ := testNetwork(t)
	d, err := configDir(n.profile)
	if err != nil {
		t.Fatal(err)
	}
	pins, err := openPins(d)
	if err != nil {
		t.Fatal(err)
	}
	if err = pins.update("phone", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	return &guiSession{network: n, dir: d, pins: pins, ctx: t.Context()}
}

func TestNativeToolActions(t *testing.T) {
	s := toolSession(t)
	var clips clipRing
	run := func(key string, o map[string]string) string {
		t.Helper()
		c := uiCommand{Accepted: true, Value: key, Options: o, FP: s.pins.get("phone")}
		if _, err := validateTool(s, c); err != nil {
			t.Fatal(key, err)
		}
		var out bytes.Buffer
		if err := executeTool(t.Context(), s, c, &clips, &out); err != nil {
			t.Fatal(key, err)
		}
		return out.String()
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.txt")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if run("sync-push", map[string]string{"folder": dir, "peer": "phone"}) == "" {
		t.Fatal("missing dry-run result")
	}
	run("outbox-group", map[string]string{"peer": "phone", "name": "friends"})
	run("outbox-broadcast", map[string]string{"name": "friends", "file": path})
	if !strings.Contains(run("outbox-list", nil), "friends") {
		t.Fatal("missing group")
	}
	run("rules-create", map[string]string{"peer": "phone", "count": "1", "ttl": "5", "limit": "1"})
	if !strings.Contains(run("rules-list", nil), "phone") {
		t.Fatal("missing rule")
	}
	if !strings.HasPrefix(run("relay-keygen", map[string]string{"folder": t.TempDir()}), "age1") {
		t.Fatal("expected public key")
	}
	for _, c := range []uiCommand{
		{Value: "clip-list"},
		{Accepted: true, Value: "outbox-run", Options: map[string]string{"args": "oops"}},
		{Accepted: true, Value: "relay-keygen", Options: map[string]string{"folder": ".."}},
		{Accepted: true, Value: "probe", Options: map[string]string{"peer": "phone"}, FP: strings.Repeat("b", 64)},
	} {
		if _, err := validateTool(s, c); err == nil {
			t.Fatal(c.Value)
		}
	}
}

func TestToolOutputFraming(t *testing.T) {
	ch := make(chan uiMsg, 40)
	w := toolWriter{t.Context(), ch, "clip-list", 1 << 20}
	b := []byte(strings.Repeat("𐍈\"<&Ж", 100000))
	if n, err := w.Write(b); err != nil || n != len(b) {
		t.Fatal(n, err)
	}
	close(ch)
	var got bytes.Buffer
	for m := range ch {
		frame, err := json.Marshal(m)
		v := m["value"].(string)
		if err != nil || len(frame) > 1<<20 || !utf8.ValidString(v) {
			t.Fatal("invalid NDJSON event")
		}
		got.WriteString(v)
	}
	if !bytes.Equal(b, got.Bytes()) {
		t.Fatal("changed output")
	}
}
func TestNativeQUICPortBusy(t *testing.T) {
	if !quicAvailable {
		t.Skip("noquic")
	}
	s := toolSession(t)
	if err := (settings{Quota: 8 << 30, QUIC: true}).save(s.dir); err != nil {
		t.Fatal(err)
	}
	listen := func(_, _ string) (net.Listener, error) {
		tcp, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		udp, err := net.ListenPacket("udp4", tcp.Addr().String())
		if err != nil {
			tcp.Close()
			return nil, err
		}
		t.Cleanup(func() { udp.Close() })
		return tcp, nil
	}
	session, err := startSession(context.Background(), s.network.api, "", listen, func(tailshare.Event) bool { return true }, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer session.close()
	if !session.quicDegraded {
		t.Fatal("no UDP warning")
	}
	conn, err := net.DialTimeout("tcp", session.listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestNativeClipboardReview(t *testing.T) {
	var clips clipRing
	for i := range clips {
		clips[i] = strings.Repeat(string(rune('A'+i)), 64<<10)
	}
	var b bytes.Buffer
	c := uiCommand{Accepted: true, Value: "clip-list"}
	s := toolSession(t)
	if err := executeTool(t.Context(), s, c, &clips, &b); err != nil {
		t.Fatal(err)
	}
	if b.Len() > 64<<10 || bytes.Count(b.Bytes(), []byte("index")) != 10 {
		t.Fatal("missing previews")
	}
	c.Value = "clip-view"
	c.Options = map[string]string{"index": "2"}
	b.Reset()
	if err := executeTool(t.Context(), s, c, &clips, &b); err != nil || b.String() != clips[1] {
		t.Fatal("incorrect full entry", err)
	}
}

func TestNativeGuestQR(t *testing.T) {
	g := newGuestTest(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ch := make(chan uiMsg, 4)
	done := make(chan error, 1)
	go func() {
		done <- guestServe(ctx, "127.0.0.1", nil, g.file, g.info, &toolWriter{ctx, ch, "guest", 1 << 20}, true)
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-done:
			t.Fatal(err)
		case e := <-ch:
			if e["id"] != "guest" || e["action"] != "output" {
				t.Fatal("invalid guest event")
			}
			if i == 0 {
				data, err := base64.StdEncoding.DecodeString(e["qr"].(string))
				if err != nil {
					t.Fatal(err)
				}
				cfg, err := png.DecodeConfig(bytes.NewReader(data))
				if err != nil || cfg.Width != 320 || cfg.Height != 320 {
					t.Fatal("QR size", err)
				}
			} else if !strings.Contains(e["value"].(string), "https://127.0.0.1:") {
				t.Fatal("missing guest URL")
			}
		}
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
}

func TestLocalizedToolResultsKeepCLIJSON(t *testing.T) {
	var b bytes.Buffer
	rs := ruleSet{}
	for lang, want := range map[string]string{"ru": "Нет правил приёма.", "en": "No receive rules."} {
		b.Reset()
		if err := operationResult(nativeOutput{&b, lang}, rs); err != nil || b.String() != want {
			t.Fatal(b.String(), err)
		}
	}
	b.Reset()
	if err := operationResult(&b, rs); err != nil || b.String() != "{}\n" {
		t.Fatal("changed CLI output", err)
	}
	rs["rule"] = receiveRule{ID: "rule", Peer: "device", Kind: "image", Pin: "sensitive", Profile: "hidden"}
	b.Reset()
	if err := operationResult(nativeOutput{&b, "ru"}, rs); err != nil || strings.Contains(b.String(), "sensitive") || strings.Contains(b.String(), "hidden") || !strings.Contains(b.String(), "Картинка") {
		t.Fatal(b.String(), err)
	}
}
