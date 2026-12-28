package main

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bropines/tailshare"
)

func TestGUIInboxDecisionStaysBoundToOffer(t *testing.T) {
	b := guiInbox{}
	a := tailshare.Event{Type: "offer", ID: "a", PeerID: "phone", Kind: "text"}
	f := tailshare.Event{Type: "offer", ID: "f", PeerID: "device", Kind: "file", Name: "file", Total: 90}
	b.update(a)
	b.update(f)
	b.update(tailshare.Event{Type: "progress", Outgoing: true, ID: "a"})
	if len(b.waiting) != 2 || b.waiting[0] != a || b.waiting[1] != f {
		t.Fatal(b)
	}
	f.Type = "accepted"
	b.update(f)
	f.Type = "progress"
	f.Done = 45
	b.update(f)
	a.Type = "expired"
	b.update(a)
	if len(b.waiting) != 1 || b.waiting[0] != f {
		t.Fatal(b)
	}
	for i := range 20 {
		b.update(tailshare.Event{Type: "received", ID: fmt.Sprint(i), Text: "private"})
	}
	if len(b.history) != 16 || b.history[0].ID != "19" || b.history[15].ID != "4" || len(b.waiting) != 1 {
		t.Fatal(b)
	}
	f.Type = "cancelled"
	b.update(f)
	if len(b.waiting) != 0 {
		t.Fatal("cancelled entry still visible")
	}
	f.Type = "progress"
	b.update(f)
	if len(b.waiting) != 0 {
		t.Fatal("stale progress resurrected closed offer")
	}
}
func TestGUIProfileAndPins(t *testing.T) {
	n, api := testNetwork(t)
	pins, err := openPins(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &guiSession{network: n, pins: pins, ctx: context.Background()}
	peers, err := s.peers()
	if err != nil || len(peers) != 1 || peers[0].trusted || peers[0].id != "phone" {
		t.Fatalf("peers %v %v", peers, err)
	}
	if err = s.validate("phone"); err != nil {
		t.Fatal(err)
	}
	if err = pins.update("phone", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	peers, err = s.peers()
	if err != nil || !peers[0].trusted {
		t.Fatal("missing verified indicator")
	}
	api.s.Self.ID = "changed"
	if _, err = s.peers(); err == nil {
		t.Fatal("reused old peers")
	}
	if err = s.validate("phone"); err == nil {
		t.Fatal("trust crossed profile")
	}
}
func TestGUISessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	_, api := testNetwork(t)
	listen := func(network, address string) (net.Listener, error) {
		if address != "100.64.0.10:28116" {
			t.Fatalf("listener %s", address)
		}
		return net.Listen("tcp4", "127.0.0.1:0")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := func() *guiSession {
		s, err := startSession(ctx, api, "", listen, func(tailshare.Event) bool { return true }, func(err error) { t.Error(err) })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := start()
	if s.id != "self" || !validPin(s.fp) || !strings.HasPrefix(s.inbox, dir) {
		t.Fatal("invalid GUI identity")
	}
	if _, err := os.Stat(s.inbox); err != nil {
		t.Fatal(err)
	}
	s.close()
	next := start()
	defer next.close()
	if next.fp != s.fp {
		t.Error("identity changed")
	}
	if s.ctx.Err() == nil {
		t.Fatal("session not cancelled")
	}
}

func TestGUILabels(t *testing.T) {
	if cleanLabel("abc\u202e\n\x00") != "abc   " {
		t.Fatal("control character not stripped")
	}
	for v, expected := range map[int64]string{32: "32 Б", 1024: "1.0 КиБ", 1536 << 10: "1.5 МиБ", 2 << 30: "2.0 ГиБ"} {
		if got := humanSize(v); got != expected {
			t.Fatalf("%d: got %q", v, got)
		}
	}
}

func TestGUIScreenQR(t *testing.T) {
	fp := strings.Repeat("3a", 32)
	for _, ip := range []string{"", "192.168.3.8"} {
		id := "nABC123"
		if ip != "" {
			id = "lan:" + ip
		}
		m, err := pairingMatrix(id, fp, ip)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range []int{171, 215, 226, 283, 339, 452} {
			pix := modulePixels(m, n)
			img := image.NewGray(image.Rect(0, 0, n, n))
			for i, v := range pix {
				if v != 0 && v != 0xffffff {
					t.Fatal("interpolated pixels")
				}
				img.Pix[i] = byte(v)
			}
			path := filepath.Join(t.TempDir(), "display.png")
			out, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			encErr := png.Encode(out, img)
			if err = out.Close(); err != nil || encErr != nil {
				t.Fatal(err, encErr)
			}
			raw, err := readPairingImage(path)
			if err != nil {
				t.Fatalf("%s / %d: %v", id, n, err)
			}
			peer, key, addr, err := parsePairing(raw)
			if err != nil || peer != id || key != fp || addr != ip {
				t.Fatal(peer, key, addr, err)
			}
		}
	}
}

func TestGUIStreamLimits(t *testing.T) {
	dir := t.TempDir()
	// Older profiles have no streams setting and may carry byte-precise CLI limits.
	old := settings{Quota: 8<<30 + 123, Rate: 64<<10 + 7, Apps: map[string]string{"https": "browser"}}
	if err := old.save(dir); err != nil {
		t.Fatal(err)
	}
	prefs, err := loadSettings(dir)
	if err != nil || prefs.Streams != 0 {
		t.Fatal(prefs, err)
	}
	for _, n := range []int{1, 8, tailshare.StreamLimit, 0} {
		modified, err := parseGUILimits(prefs, "8192", "64", fmt.Sprint(n))
		if err != nil {
			t.Fatal(err)
		}
		if err = modified.save(dir); err != nil {
			t.Fatal(err)
		}
		prefs, err = loadSettings(dir)
		if err != nil || prefs.Streams != n || prefs.Quota != old.Quota || prefs.Rate != old.Rate || prefs.Apps["https"] != "browser" {
			t.Fatal(prefs, err)
		}
	}
	for _, bad := range []string{"", "-1", "1.5", "33", "4294967297"} {
		if _, err := parseGUILimits(prefs, "8192", "64", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, n := range []int{-1, tailshare.StreamLimit + 1} {
		prefs.Streams = n
		if err := prefs.save(dir); err == nil {
			t.Errorf("saved invalid streams %d", n)
		}
	}
	prefs, err = parseGUILimits(prefs, "16384", "0", "4")
	if err != nil || prefs.Quota != 16<<30 || prefs.Rate != 0 || prefs.Streams != 4 {
		t.Fatal(prefs, err)
	}
	if err = prefs.save(dir); err != nil {
		t.Fatal(err)
	}
	c := &console{dir: dir, out: io.Discard}
	if _, err = c.command(context.Background(), []string{"settings", "1048576", "65536"}); err != nil {
		t.Fatal(err)
	}
	prefs, err = loadSettings(dir)
	if err != nil || prefs.Streams != 4 || prefs.Rate != 65536 || prefs.Quota != 1048576 {
		t.Fatal(prefs, err)
	}
}
