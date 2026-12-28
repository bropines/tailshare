package core

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const link = "https://example.org/проверка?q=a&b=c"

type node struct {
	*Engine
	events chan Event
}

func pair(t testing.TB, ttl time.Duration, bad int) (node, node) {
	t.Helper()
	return pairLimits(t, ttl, bad, [2]int{})
}

func pairLimits(t testing.TB, ttl time.Duration, bad int, limits [2]int) (node, node) {
	t.Helper()
	return pairConfigured(t, ttl, bad, limits, nil)
}

func pairConfigured(t testing.TB, ttl time.Duration, bad int, limits [2]int, configure func(int, *Config)) (node, node) {
	t.Helper()
	var n [2]node
	var c [2]tls.Certificate
	var l [2]net.Listener
	for i := range n {
		var err error
		c[i], err = LoadIdentity(filepath.Join(t.TempDir(), "identity"))
		if err != nil {
			t.Fatal(err)
		}
		l[i], err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		events := make(chan Event, 32)
		other := 1 - i
		pin := Fingerprint(c[other])
		if bad == i {
			pin = strings.Repeat("0", 64)
		}
		cfg := Config{ValidateReuse: func(ctx context.Context, _ string, _ net.Conn) error { return ctx.Err() }, MaxStreams: limits[i], ReceiveDir: t.TempDir(), Certificate: c[i], OfferTTL: ttl, Pin: func(p string) string {
			if p == "peer" {
				return pin
			}
			return ""
		},
			Identify: func(context.Context, net.Conn) (string, error) { return "peer", nil },
			Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp4", l[other].Addr().String())
			},
			Event: func(ev Event) { events <- ev }}
		if configure != nil {
			configure(i, &cfg)
		}
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		n[i] = node{e, events}
		done := make(chan error, 1)
		go func() { done <- e.Serve(l[i]) }()
		t.Cleanup(func() {
			e.Close()
			select {
			case err := <-done:
				if err != nil && !errors.Is(err, ErrClosed) {
					t.Error(err)
				}
			case <-time.After(time.Second):
				t.Error("listener did not close")
			}
		})
	}
	return n[0], n[1]
}
func (n node) next(t testing.TB, kind string) Event {
	t.Helper()
	select {
	case ev := <-n.events:
		if ev.Type != kind || ev.PeerID != "peer" || ev.ID == "" || kind != "received" && ev.URL != "" {
			t.Fatalf("unexpected event: %+v", ev)
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("missing " + kind)
		return Event{}
	}
}
func (n node) send(ctx context.Context) chan error {
	result := make(chan error, 1)
	go func() { result <- n.SendLink(ctx, "peer", link) }()
	return result
}
func TestRoundTrip(t *testing.T) {
	a, b := pair(t, 0, -1)
	for i := 0; i < 2; i++ {
		if err := a.Probe(context.Background(), "peer"); err != nil {
			t.Fatal(err)
		}
		done := a.send(context.Background())
		offer := b.next(t, "offer")
		if err := b.Accept(offer.ID); err != nil {
			t.Fatal(err)
		}
		if err := b.Reject(offer.ID); err != ErrOffer {
			t.Fatal(err)
		}
		got := b.next(t, "received")
		if got.ID != offer.ID || got.URL != link {
			t.Fatal(got)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		a, b = b, a
	}
}
func TestConsent(t *testing.T) {
	a, b := pair(t, 0, -1)
	done := a.send(context.Background())
	offer := b.next(t, "offer")
	b.mu.Lock()
	var wireID string
	for id := range b.pending {
		wireID = id
	}
	b.mu.Unlock()
	if err := b.deliver("peer", wireID, link); err != ErrOffer {
		t.Fatal(err)
	}
	if err := <-a.send(context.Background()); err != ErrBusy {
		t.Fatal(err)
	}
	if err := b.Reject(offer.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != ErrRejected {
		t.Fatal(err)
	}
	if _, err := b.propose("peer", wireID, 2); err != ErrBusy {
		t.Fatal(err)
	}
	if err := b.Accept(offer.ID); err != ErrOffer {
		t.Fatal(err)
	}
}
func TestExpired(t *testing.T) {
	a, b := pair(t, 100*time.Millisecond, -1)
	done := a.send(context.Background())
	b.next(t, "offer")
	b.next(t, "expired")
	if err := <-done; err != ErrExpired {
		t.Fatal(err)
	}
}
func TestCancelled(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := a.send(ctx)
	b.next(t, "offer")
	cancel()
	if err := <-done; err == nil {
		t.Fatal("sent after cancellation")
	}
	b.next(t, "cancelled")
}
func TestWrongPin(t *testing.T) {
	for i := 0; i < 2; i++ {
		a, b := pair(t, 0, i)
		if err := a.Probe(context.Background(), "peer"); err == nil {
			t.Fatal("accepted invalid pin")
		}
		if len(b.events) != 0 {
			t.Fatal("unexpected event")
		}
	}
}
func TestBinding(t *testing.T) {
	_, b := pair(t, 0, -1)
	id, _ := newID()
	if _, err := b.propose("peer", id, len(link)); err != nil {
		t.Fatal(err)
	}
	if err := b.Accept(id); err != ErrOffer {
		t.Fatal("wire ID used as approval")
	}
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	if b.deliver("other", id, link) != ErrOffer || b.deliver("peer", id, link+"x") != ErrOffer {
		t.Fatal("wrong sender or size")
	}
	if b.deliver("peer", id, link) != nil || b.deliver("peer", id, link) != ErrOffer {
		t.Fatal("duplicate delivery")
	}
}
func TestClose(t *testing.T) {
	a, b := pair(t, 0, -1)
	done := a.send(context.Background())
	offer := b.next(t, "offer")
	b.Close()
	if err := <-done; err == nil {
		t.Fatal("closed engine delivered")
	}
	if b.Accept(offer.ID) != ErrOffer {
		t.Fatal("closed engine accepted")
	}
}
func TestValidation(t *testing.T) {
	for _, s := range []string{"", "http://", "file:///tmp/x", "javascript:alert(1)", "https://user@example.com", "https://x\ny", "https://x\\y", "https://x/\u202e", "https://x/" + strings.Repeat("a", maxLink)} {
		if validLink(s) {
			t.Error("invalid link accepted")
		}
	}
}
func TestIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.pem")
	first, err := LoadIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadIdentity(path)
	if err != nil || Fingerprint(first) != Fingerprint(second) {
		t.Fatal("identity did not persist")
	}
	if err = os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadIdentity(path); err == nil {
		t.Fatal("corrupt identity overwritten")
	}
}

func TestAcceptedHasIndependentDeliveryWindow(t *testing.T) {
	_, b := pair(t, 100*time.Millisecond, -1)
	id, _ := newID()
	if _, err := b.propose("peer", id, len(link)); err != nil {
		t.Fatal(err)
	}
	ev := b.next(t, "offer")
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := b.deliver("peer", id, link); err != nil {
		t.Fatal(err)
	}
	b.next(t, "received")
}

func TestOldDecisionCannotConfirmReusedWireID(t *testing.T) {
	_, b := pair(t, 0, -1)
	id, _ := newID()
	if _, err := b.propose("peer", id, len(link)); err != nil {
		t.Fatal(err)
	}
	first := b.next(t, "offer")
	if err := b.Reject(first.ID); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.seen[id] = time.Now().Add(-time.Minute)
	b.mu.Unlock()
	if _, err := b.propose("peer", id, len(link)); err != nil {
		t.Fatal(err)
	}
	next := b.next(t, "offer")
	if first.ID == next.ID || b.Accept(first.ID) != ErrOffer {
		t.Fatal("stale decision accepted")
	}
	if b.deliver("peer", id, link) != ErrOffer {
		t.Fatal("delivered without second decision")
	}
}

// BenchmarkLink measures a local offer and delivery, including two mutual TLS
// handshakes. Consent is immediate. No VPN, SOCKS or user interaction is timed.
func BenchmarkLink(b *testing.B) {
	a, receiver := pair(b, 0, -1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i > 0 && i%1000 == 0 {
			b.StopTimer()
			receiver.mu.Lock()
			clear(receiver.seen)
			receiver.mu.Unlock()
			b.StartTimer()
		}
		done := a.send(context.Background())
		offer := receiver.next(b, "offer")
		if err := receiver.Accept(offer.ID); err != nil {
			b.Fatal(err)
		}
		receiver.next(b, "received")
		if err := <-done; err != nil {
			b.Fatal(err)
		}
	}
}

func TestCloseCancelsPendingOnce(t *testing.T) {
	_, b := pair(t, 0, -1)
	propose := func() *offer {
		t.Helper()
		id, _ := newID()
		o, err := b.propose("peer", id, len(link))
		if err != nil {
			t.Fatal(err)
		}
		b.next(t, "offer")
		return o
	}
	if err := b.Reject(propose().localID); err != nil {
		t.Fatal(err)
	}
	accepted := propose()
	if err := b.Accept(accepted.localID); err != nil {
		t.Fatal(err)
	}
	waiting := propose()
	for i := 0; i < 2; i++ {
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// A timer already scheduled before Close must not emit a second event.
	b.expire(waiting.meta.ID, waiting, "expired")
	want := map[string]bool{accepted.localID: true, waiting.localID: true}
	for len(b.events) > 0 {
		ev := <-b.events
		if ev.Type != "cancelled" || !want[ev.ID] {
			t.Fatalf("unexpected event: %+v", ev)
		}
		delete(want, ev.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing cancellations: %v", want)
	}
}
