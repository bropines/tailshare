package core

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAccessKinds(t *testing.T) {
	src := driveFixture(t, []byte("hello"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, tc := range []struct {
		kind string
		size int64
		send func(node) error
	}{
		{"file", 5, func(n node) error { return n.SendFile(ctx, "peer", src.Name(), "file.txt", "text/plain") }},
		{"image", 5, func(n node) error { return n.SendFile(ctx, "peer", src.Name(), "test.png", "image/png") }},
		{"batch", 10, func(n node) error {
			return n.SendBatch(ctx, "peer", []Item{{Name: "one", Path: src.Name()}, {Name: "two", Path: src.Name()}})
		}},
		{"text", 2, func(n node) error { return n.SendText(ctx, "peer", "Ж") }},
		{"link", int64(len(link)), func(n node) error { return n.SendLink(ctx, "peer", link) }},
		{"wifi", 0, func(n node) error { return n.SendWiFi(ctx, "peer", p7Network()) }},
		{"stream", 5, func(n node) error {
			return n.SendStream(ctx, "peer", "clip", "audio/wav", 5, strings.NewReader("hello"))
		}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var deny [2]atomic.Bool
			var dialed atomic.Bool
			a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
				pin := c.Pin("peer")
				c.AllowWiFi = true
				c.ConsumeStream = func(_ context.Context, _ Event, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }
				if i == 0 {
					orig := c.Dial
					c.Dial = func(ctx context.Context, id string) (net.Conn, error) { dialed.Store(true); return orig(ctx, id) }
				}
				c.Authorize = func(r AccessRequest) bool {
					if r.PeerID != "peer" || r.Pin != pin || r.Outgoing != (i == 0) || r.Kind != tc.kind || r.Size != tc.size || tc.kind == "wifi" && (r.Name != "" || r.MIME != "") {
						t.Errorf("unexpected access request %+v", r)
						return false
					}
					return !deny[i].Load()
				}
			})
			deny[0].Store(true)
			if err := tc.send(a); err != ErrRejected || dialed.Load() {
				t.Fatal("outbound", err)
			}
			deny[0].Store(false)
			deny[1].Store(true)
			if err := tc.send(a); err != ErrRejected || len(b.events) > 0 || !dialed.Load() {
				t.Fatal("inbound", err)
			}
			deny[1].Store(false)
			done := make(chan error, 1)
			go func() { done <- tc.send(a) }()
			offer := b.next(t, "offer")
			if err := b.Accept(offer.ID); err != nil {
				t.Fatal(err)
			}
			if err := p7Wait(t, done); err != nil {
				t.Fatal(err)
			}
			for {
				ev := p7Wait(t, b.events)
				if ev.Type == "received" && ev.ID == offer.ID {
					break
				}
				if ev.Type != "progress" {
					t.Fatal(ev.Type)
				}
			}
		})
	}
}

func TestAccessChangedDuringConsent(t *testing.T) {
	var deny atomic.Bool
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			c.Authorize = func(AccessRequest) bool { return !deny.Load() }
		}
	})
	done := a.send(context.Background())
	ev := b.next(t, "offer")
	deny.Store(true)
	if err := b.Accept(ev.ID); err != ErrRejected {
		t.Fatal(err)
	}
	if err := p7Wait(t, done); err != ErrRejected {
		t.Fatal(err)
	}
	if b.next(t, "cancelled").ID != ev.ID {
		t.Fatal("cancellation lost")
	}
}

func TestAccessDoesNotBlockShutdown(t *testing.T) {
	waiting, release := make(chan struct{}), make(chan struct{})
	var block atomic.Bool
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			c.Authorize = func(AccessRequest) bool {
				if block.Load() {
					close(waiting)
					<-release
				}
				return true
			}
		}
	})
	done := a.send(context.Background())
	ev := b.next(t, "offer")
	block.Store(true)
	result := make(chan error, 1)
	go func() { result <- b.Accept(ev.ID) }()
	p7Wait(t, waiting)
	closed := make(chan bool, 1)
	go func() { b.Close(); closed <- true }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("policy held lock")
	}
	close(release)
	if err := p7Wait(t, result); err != ErrOffer {
		t.Fatal(err)
	}
	if err := p7Wait(t, done); err == nil {
		t.Fatal("stale acceptance")
	}
}

func TestAccessDrive(t *testing.T) {
	var denied, stop atomic.Bool
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	file := driveFixture(t, []byte("hello"))
	var single *Drive
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			var err error
			single, err = NewDrive(ctx, driveFixture(t, []byte("separate")), map[string]string{"peer": c.Pin("peer")})
			if err != nil {
				t.Fatal(err)
			}
			c.Drive = single
		}
		c.Authorize = func(r AccessRequest) bool {
			if r.Outgoing != (i == 1) || r.Size != -1 {
				t.Errorf("%+v", r)
				return false
			}
			if r.Kind == "drive-publish" {
				return r.Name == "folder" && !stop.Load()
			}
			return r.Kind == "drive" && (!denied.Load() || i != 0)
		}
	})
	if _, err := a.OpenDrive(ctx, single.ID(), "peer"); err == nil {
		t.Fatal("single drive bypassed directory policy")
	}
	items := []Item{{Name: "folder", Dir: true}, {Name: "folder/test", Path: file.Name()}}
	if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), append(items, Item{Name: "other", Dir: true}), time.Minute); err != ErrRejected {
		t.Fatal("mixed roots", err)
	}
	if err := b.PublishDrive(ctx, "peer", b.cfg.Pin("peer"), items, time.Minute); err != nil {
		t.Fatal(err)
	}
	list, err := a.ListDrive(ctx, "peer")
	if err != nil || len(list) != 2 {
		t.Fatal(err)
	}
	id := list[1].ID
	r, err := a.OpenDrive(ctx, id, "peer")
	if err != nil {
		t.Fatal(err)
	}
	cache, err := r.SmartReader(ctx, CacheConfig{RAMBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	old := r.CachedReader()
	for _, read := range []func(context.Context, []byte, int64) (int, error){cache.ReadAtContext, old.ReadAtContext} {
		if _, err = read(ctx, make([]byte, 5), 0); err != nil {
			t.Fatal(err)
		}
		denied.Store(true)
		if _, err = read(ctx, make([]byte, 5), 0); err != ErrRejected {
			t.Fatal("cached read", err)
		}
		denied.Store(false)
	}
	denied.Store(true)
	if _, err = a.ListDrive(ctx, "peer"); err != ErrRejected {
		t.Fatal(err)
	}
	if _, err = r.Fetch(ctx, io.Discard, file); err != ErrRejected {
		t.Fatal("basis reuse", err)
	}
	denied.Store(false)
	stop.Store(true)
	if _, err = a.ListDrive(ctx, "peer"); err == nil {
		t.Fatal("revoked listing")
	}
	if _, err = r.ReadAt(make([]byte, 1), 0); err == nil {
		t.Fatal("revoked snapshot")
	}
}

func TestAccessRevokedBeforePublication(t *testing.T) {
	var deny atomic.Bool
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			c.Authorize = func(AccessRequest) bool { return !deny.Load() }
			// Simulate a change while the receiver verifies the completed file.
			c.MarkFile = func(string) error { deny.Store(true); return nil }
		}
	})
	src := driveFixture(t, []byte("hello"))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.SendFile(ctx, "peer", src.Name(), "file.txt", "text/plain") }()
	ev := b.next(t, "offer")
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	if err := p7Wait(t, done); err != ErrFile || !deny.Load() {
		t.Fatal("sender", err)
	}
	for {
		result := p7Wait(t, b.events)
		if result.Type == "progress" {
			continue
		}
		if result.Type != "failed" || result.ID != ev.ID || result.Path != "" {
			t.Fatal("unexpected result", result.Type)
		}
		break
	}
	if _, err := os.Stat(filepath.Join(b.cfg.ReceiveDir, ev.ID+".bin")); !os.IsNotExist(err) {
		t.Fatal("published despite revocation", err)
	}
}

func TestAccessCachedPinRevocationWithoutPolicy(t *testing.T) {
	r := cacheDrive(t, []byte("hello"), nil)
	var revoked atomic.Bool
	pin := r.e.cfg.Pin
	r.e.cfg.Pin = func(peer string) string {
		if revoked.Load() {
			return ""
		}
		return pin(peer)
	}
	ctx := context.Background()
	c := cacheReader(t, r, CacheConfig{RAMBytes: 1 << 20})
	old := r.CachedReader()
	for _, read := range []func(context.Context, []byte, int64) (int, error){c.ReadAtContext, old.ReadAtContext} {
		if _, err := read(ctx, make([]byte, 1), 0); err != nil {
			t.Fatal(err)
		}
		revoked.Store(true)
		if n, err := read(ctx, make([]byte, 1), 0); n != 0 || err != ErrRejected {
			t.Fatal("cached read", n, err)
		}
		revoked.Store(false)
	}
}
