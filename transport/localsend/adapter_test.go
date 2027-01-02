package localsend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	ts "github.com/bropines/tailshare"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	cert, err := ts.LoadIdentity(filepath.Join(dir, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	inbox := t.TempDir()
	if err := os.Chmod(inbox, 0700); err != nil {
		t.Fatal(err)
	}
	return Config{Certificate: cert, Local: netip.MustParsePrefix("127.0.0.1/8"), Alias: "test", Inbox: inbox, MaxBytes: 16 << 20, Confirm: func(context.Context, Offer) bool { return true }, Allow: func(string, Permission) bool { return true }}
}
func testPair(t *testing.T, modify func(*Config, *Config)) (*Adapter, Peer, <-chan Receipt) {
	t.Helper()
	c, s := testConfig(t), testConfig(t)
	s.Allow = func(pin string, _ Permission) bool { return ts.Fingerprint(c.Certificate) == pin }
	c.Allow = func(pin string, _ Permission) bool { return ts.Fingerprint(s.Certificate) == pin }
	results := make(chan Receipt, 5)
	s.Received = func(r Receipt) { results <- r }
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	s.Port = uint16(l.Addr().(*net.TCPAddr).Port)
	if modify != nil {
		modify(&c, &s)
	}
	a, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(s)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- b.serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("server blocked")
		}
	})
	return a, Peer{Address: netip.AddrPortFrom(s.Local.Addr(), s.Port), Alias: s.Alias, Fingerprint: ts.Fingerprint(s.Certificate)}, results
}
func fixture(t *testing.T, name string, data []byte) Source {
	t.Helper()
	f, e := os.CreateTemp(t.TempDir(), "file")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { f.Close() })
	if _, e = f.Write(data); e != nil {
		t.Fatal(e)
	}
	return Source{Name: name, File: f}
}
func TestLocalSendV2(t *testing.T) {
	a, p, got := testPair(t, nil)
	ctx := t.Context()
	if q, e := a.Register(ctx, p); e != nil || p != q {
		t.Fatal(e, q)
	}
	const msg = "Привет\nhttps://example.org"
	if e := a.SendText(ctx, p, msg); e != nil {
		t.Fatal(e)
	}
	if r := <-got; r.Text != msg || len(r.Paths) > 0 || r.Peer.Fingerprint != ts.Fingerprint(a.cfg.Certificate) {
		t.Fatal("text mismatch")
	}
	data := map[string][]byte{"empty.dat": {}, "photo.png": bytes.Repeat([]byte{0, 255, 1}, 1<<19), "Документ.txt": []byte(msg)}
	var files []Source
	for name, b := range data {
		files = append(files, fixture(t, name, b))
	}
	if e := a.SendFiles(ctx, p, files); e != nil {
		t.Fatal(e)
	}
	result := <-got
	if len(result.Files) != len(files) || len(result.Paths) != len(files) {
		t.Fatal("lost file")
	}
	for i, m := range result.Files {
		b, e := os.ReadFile(result.Paths[i])
		if e != nil || !bytes.Equal(b, data[m.Name]) || sum(b) != m.SHA256 || filepath.Base(result.Paths[i]) == m.Name {
			t.Fatal("corrupt file", m, e)
		}
	}
}
func TestPermissionBoundaries(t *testing.T) {
	var prompts atomic.Int32
	for _, mode := range []string{"wrong-pin", "deny-client", "deny-server", "reject-client", "reject-server", "revoke", "limit", "reuse"} {
		t.Run(mode, func(t *testing.T) {
			var revoked atomic.Bool
			a, p, got := testPair(t, func(c, s *Config) {
				orig := s.Allow
				s.Allow = func(pin string, op Permission) bool {
					return orig(pin, op) && !revoked.Load() && (mode != "deny-server" || op == Register)
				}
				if mode == "wrong-pin" {
					c.Allow = func(string, Permission) bool { return true }
				}
				if mode == "deny-client" {
					c.Allow = func(string, Permission) bool { return false }
				}
				c.Confirm = func(context.Context, Offer) bool { return mode != "reject-client" }
				s.Confirm = func(context.Context, Offer) bool {
					prompts.Add(1)
					if mode == "revoke" {
						revoked.Store(true)
					}
					return mode != "reject-server"
				}
				if mode == "limit" {
					s.MaxBytes = 1
				}
			})
			if mode == "wrong-pin" {
				p.Fingerprint = strings.Repeat("a", 64)
			}
			if mode == "reuse" {
				p.Fingerprint = ts.Fingerprint(a.cfg.Certificate)
			}
			prompts.Store(0)
			if e := a.SendText(t.Context(), p, "hello"); e == nil {
				t.Fatal("unexpected success")
			}
			if mode != "reject-server" && mode != "revoke" && prompts.Load() != 0 {
				t.Fatal("unexpected prompt")
			}
			if len(got) > 0 {
				t.Fatal("unexpected receipt")
			}
		})
	}
}
func TestFilesAndRecovery(t *testing.T) {
	var inbox string
	a, p, got := testPair(t, func(c, s *Config) { inbox = s.Inbox })
	for _, name := range []string{"../test", "x\\y", "a:", "CON.txt", "a. ", "a\x00b", " .", "a\u202Eb"} {
		if err := a.SendFiles(t.Context(), p, []Source{fixture(t, name, []byte("ab"))}); !errors.Is(err, ErrInvalid) {
			t.Fatal(name, err)
		}
	}
	const size int64 = 2
	prepare := func() acceptance {
		n := size
		proposal := proposal{a.info, map[string]metadata{"first": {ID: "first", Name: "a", Type: "image/png", Size: &n, Hash: sum([]byte("ok"))}, "second": {ID: "second", Name: "b", Type: "image/png", Size: &n}}}
		data, _ := json.Marshal(proposal)
		_, reply, err := a.post(t.Context(), p, SendFile, "prepare-upload", bytes.NewReader(data), int64(len(data)))
		var v acceptance
		if err != nil || !parse(reply, &v) {
			t.Fatal("prepare", err)
		}
		return v
	}
	send := func(v acceptance, id, key, body string) error {
		_, _, e := a.post(t.Context(), p, SendFile, fmt.Sprintf("upload?sessionId=%s&fileId=%s&token=%s", v.Session, id, key), strings.NewReader(body), int64(len(body)))
		return e
	}
	empty := func() {
		entries, e := os.ReadDir(inbox)
		if e != nil || len(entries) != 0 || len(got) != 0 {
			t.Fatal("partial data published", entries, e)
		}
	}
	v := prepare()
	if e := send(v, "first", v.Files["second"], "ok"); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	if e := send(v, "first", v.Files["first"], "no"); !errors.Is(e, ErrIntegrity) {
		t.Fatal(e)
	}
	empty()
	v = prepare()
	if e := send(v, "first", v.Files["first"], "ok"); e != nil {
		t.Fatal(e)
	}
	if e := send(v, "first", v.Files["first"], "ok"); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	if _, _, e := a.post(t.Context(), p, SendFile, "cancel?sessionId="+v.Session, nil, 0); e != nil {
		t.Fatal(e)
	}
	empty()
	v = prepare()
	if e := send(v, "second", v.Files["second"], "abc"); e == nil {
		t.Fatal("oversized file")
	}
	empty()
	v = prepare()
	done := make(chan error, 2)
	for id, key := range v.Files {
		go func() { done <- send(v, id, key, "ok") }()
	}
	for range 2 {
		if e := <-done; e != nil {
			t.Fatal(e)
		}
	}
	if len(got) != 1 {
		t.Fatal("parallel upload")
	}
}
func TestSourceChange(t *testing.T) {
	for _, side := range []string{"before-hash", "before-upload"} {
		t.Run(side, func(t *testing.T) {
			src := fixture(t, "changed.bin", []byte("initial bytes"))
			a, p, got := testPair(t, func(c, s *Config) {
				mutate := func(context.Context, Offer) bool { return src.File.Truncate(1) == nil }
				if side == "before-hash" {
					c.Confirm = mutate
				} else {
					s.Confirm = mutate
				}
			})
			if e := a.SendFiles(t.Context(), p, []Source{src}); !errors.Is(e, ErrIntegrity) || len(got) > 0 {
				t.Fatal(e)
			}
		})
	}
}
func TestConfigAndDiscovery(t *testing.T) {
	c := testConfig(t)
	for _, f := range []func(*Config){func(c *Config) { c.Allow = nil }, func(c *Config) { c.Confirm = nil }, func(c *Config) { c.Local = netip.MustParsePrefix("0.0.0.0/0") }, func(c *Config) { c.MaxBytes = 0 }} {
		bad := c
		f(&bad)
		if _, err := New(bad); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	a, _ := New(c)
	b, _ := New(testConfig(t))
	d := b.info
	d.Announce = true
	wire, _ := json.Marshal(d)
	ip := c.Local.Addr()
	if p, reply, ok := a.hint(ip, wire); !ok || !reply || p.Address.Port() != DefaultPort || p.Fingerprint != ts.Fingerprint(b.cfg.Certificate) {
		t.Fatal(p)
	}
	if _, _, ok := a.hint(netip.MustParseAddr("10.0.0.23"), wire); ok {
		t.Fatal("other subnet")
	}
	if _, _, ok := b.hint(ip, wire); ok {
		t.Fatal("self")
	}
	d.Protocol = "http"
	wire, _ = json.Marshal(d)
	if _, _, ok := a.hint(ip, wire); ok {
		t.Fatal("plaintext")
	}
}

// Requires a loopback-only network namespace. The interop script opts in.
func TestIsolatedMulticast(t *testing.T) {
	if os.Getenv("LOCALSEND_ISOLATED") != "1" {
		t.Skip("needs multicast-enabled isolated loopback")
	}
	iface, err := net.InterfaceByName("lo")
	if err != nil || iface.Flags&net.FlagLoopback == 0 {
		t.Fatal(err)
	}
	found := make(chan Peer, 1)
	cfg := testConfig(t)
	cfg.Found = func(p Peer) {
		select {
		case found <- p:
		default:
		}
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- a.Discover(ctx, iface) }()
	conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 167), Port: DefaultPort})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hint := b.info
	hint.Announce = true
	wire, _ := json.Marshal(hint)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case p := <-found:
			if p.Fingerprint != ts.Fingerprint(b.cfg.Certificate) {
				t.Fatal(p)
			}
			stop()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			return
		case <-ticker.C:
			if _, err := conn.Write(wire); err != nil {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestLocalSendReplacedInbox(t *testing.T) {
	var dir string
	a, p, got := testPair(t, func(_, s *Config) { dir = s.Inbox })
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	err := a.SendFiles(t.Context(), p, []Source{fixture(t, "demo", []byte("ab"))})
	if err == nil || len(got) != 0 {
		t.Fatal("accepted a replacement inbox")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestLocalSendUploadDeadline(t *testing.T) {
	a, err := New(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		r := &receiver{a: a, ctx: t.Context()}
		u := new(upload)
		r.mu.Lock()
		r.startUploadLocked(u)
		u.timer.Reset(9 * time.Hour)
		r.mu.Unlock()
		time.Sleep(8*time.Hour - time.Second)
		synctest.Wait()
		r.mu.Lock()
		if r.current != u {
			t.Fatal("session ended early")
		}
		r.mu.Unlock()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if r.current != nil || u.ctx.Err() != context.DeadlineExceeded {
			t.Fatal("session survived deadline")
		}
	})
}
