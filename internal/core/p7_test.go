package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func p7Pair(t *testing.T, consume func(context.Context, Event, io.Reader) error) (node, node) {
	t.Helper()
	return pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			c.AllowWiFi = true
			c.ConsumeStream = consume
		}
	})
}

func p7Wait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for transfer")
	}
	var zero T
	return zero
}

func p7Network() WiFi {
	return WiFi{SSID: "test-network-445", Security: "WPA3", Password: "test-secret-445", Hidden: true}
}

func TestP7UnsupportedByDefault(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := a.SendWiFi(ctx, "peer", p7Network()); err == nil || ctx.Err() != nil {
		t.Fatal("Wi-Fi not declined promptly")
	}
	src := strings.NewReader("abc")
	if err := a.SendStream(ctx, "peer", "sample.mp4", "video/mp4", 3, src); err == nil || ctx.Err() != nil {
		t.Fatal("stream not declined promptly")
	}
	if src.Len() != 3 || len(b.events) > 0 {
		t.Fatal("unsupported transfer consumed input or emitted an event")
	}
}

func TestP7WiFiConsentAndSecrecy(t *testing.T) {
	a, b := p7Pair(t, nil)
	w := p7Network()
	verifyJSON := func(event Event) {
		t.Helper()
		raw, err := json.Marshal(event)
		if err != nil || bytes.Contains(raw, []byte(w.SSID)) || bytes.Contains(raw, []byte(w.Password)) || bytes.Contains(raw, []byte("password")) {
			t.Fatal("sensitive Wi-Fi data in serialized event")
		}
	}
	for _, accept := range []bool{false, true} {
		done := make(chan error, 1)
		go func() { done <- a.SendWiFi(context.Background(), "peer", w) }()
		ev := p7Wait(t, b.events)
		if ev.Type != "offer" || ev.Kind != "wifi" || ev.WiFi != nil || ev.Text != "" || ev.Total != 0 || ev.Name != "" {
			t.Fatal("unexpected Wi-Fi offer")
		}
		verifyJSON(ev)
		if !accept {
			if err := b.Reject(ev.ID); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(p7Wait(t, done), ErrRejected) || len(b.events) != 0 {
				t.Fatal("Wi-Fi rejection failed")
			}
			continue
		}
		if err := b.Accept(ev.ID); err != nil {
			t.Fatal(err)
		}
		got := p7Wait(t, b.events)
		if got.ID != ev.ID || got.Type != "received" || got.Kind != "wifi" || got.WiFi == nil || *got.WiFi != w || got.Text != "" {
			t.Fatal("unexpected Wi-Fi receipt")
		}
		verifyJSON(got)
		if p7Wait(t, done) != nil {
			t.Fatal("missing Wi-Fi confirmation")
		}
	}
}

func TestP7StreamConsentAndEarlyConsumption(t *testing.T) {
	first := make(chan byte, 1)
	consumed := make(chan []byte, 1)
	a, b := p7Pair(t, func(ctx context.Context, ev Event, r io.Reader) error {
		if ev.Type != "stream" || ev.Kind != "stream" || ev.Name != "audio.bin" || ev.MIME != "audio/mpeg" {
			return ErrProtocol
		}
		var one [1]byte
		if _, err := io.ReadFull(r, one[:]); err != nil {
			return err
		}
		first <- one[0]
		rest, err := io.ReadAll(r)
		consumed <- append(one[:], rest...)
		return err
	})
	done := make(chan error, 1)
	rejected := strings.NewReader("test")
	go func() { done <- a.SendStream(context.Background(), "peer", "audio.bin", "audio/mpeg", 4, rejected) }()
	offer := b.next(t, "offer")
	if err := b.Reject(offer.ID); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(p7Wait(t, done), ErrRejected) || rejected.Len() != 4 || len(first) > 0 {
		t.Fatal("stream not rejected before consumption")
	}
	reader, writer := io.Pipe()
	defer writer.Close()
	defer reader.Close()
	prefix := bytes.Repeat([]byte{7}, 128<<10)
	total := int64(len(prefix) + 1)
	go func() { done <- a.SendStream(context.Background(), "peer", "audio.bin", "audio/mpeg", total, reader) }()
	offer = b.next(t, "offer")
	if offer.Kind != "stream" || offer.Total != total {
		t.Fatal("invalid offer")
	}
	if err := b.Accept(offer.ID); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { _, err := writer.Write(prefix); written <- err }()
	// The final byte does not exist until the receiver consumes the first.
	if p7Wait(t, first) != 7 || p7Wait(t, written) != nil {
		t.Fatal("early stream delivery failed")
	}
	if len(done) != 0 || b.next(t, "progress").Done >= total {
		t.Fatal("premature completion")
	}
	go func() { _, err := writer.Write([]byte{8}); writer.Close(); written <- err }()
	if p7Wait(t, written) != nil || !bytes.Equal(p7Wait(t, consumed), append(prefix, 8)) {
		t.Fatal("stream contents changed")
	}
	got := fileResult(t, b)
	if got.Type != "received" || got.ID != offer.ID || got.Done != total || got.Path != "" {
		t.Fatal("incorrect stream completion")
	}
	if err := p7Wait(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestP7StreamFailure(t *testing.T) {
	for _, scenario := range []string{"short", "corrupt"} {
		t.Run(scenario, func(t *testing.T) {
			a, b := p7Pair(t, func(_ context.Context, _ Event, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err })
			data := bytes.Repeat([]byte{42}, 128<<10)
			done := make(chan error, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			go func() {
				if scenario == "short" {
					done <- a.SendStream(ctx, "peer", "data.bin", "application/octet-stream", int64(len(data)+1), bytes.NewReader(data))
					return
				}
				id, err := newID()
				if err == nil {
					err = a.exchange(ctx, "peer", "POST", offers, &message{ID: id, Kind: "stream", Total: int64(len(data)), Name: "data.bin", MIME: "application/octet-stream"}, "accepted")
				}
				if err == nil {
					sum := sha256.Sum256(data)
					sum[0] ^= 1
					payload := append(data, sum[:]...)
					err = a.exchange(ctx, "peer", "PUT", streamsPath+id, &message{Total: int64(len(payload)), payload: bytes.NewReader(payload)}, "delivered")
				}
				done <- err
			}()
			offer := b.next(t, "offer")
			if err := b.Accept(offer.ID); err != nil {
				t.Fatal(err)
			}
			if err := p7Wait(t, done); err == nil || ctx.Err() != nil {
				t.Fatal("invalid stream was acknowledged or stalled")
			}
			if fail := fileResult(t, b); fail.Type != "failed" || fail.ID != offer.ID || fail.Kind != "stream" || len(b.events) != 0 {
				t.Fatal("incorrect stream failure")
			}
		})
	}
}

func TestP7StreamRevoke(t *testing.T) {
	var revoked atomic.Bool
	seen := make(chan int, 1)
	a, b := pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i != 1 {
			return
		}
		pin := c.Pin
		c.Pin = func(peer string) string {
			if revoked.Load() {
				return ""
			}
			return pin(peer)
		}
		c.ConsumeStream = func(ctx context.Context, ev Event, r io.Reader) error {
			revoked.Store(true)
			n, err := io.Copy(io.Discard, r)
			seen <- int(n)
			return err
		}
	})
	done := make(chan error, 1)
	go func() {
		done <- a.SendStream(context.Background(), "peer", "test.bin", "application/octet-stream", 4, strings.NewReader("test"))
	}()
	offer := b.next(t, "offer")
	if err := b.Accept(offer.ID); err != nil {
		t.Fatal(err)
	}
	if p7Wait(t, seen) != 0 || p7Wait(t, done) == nil {
		t.Fatal("delivered after revocation")
	}
	b.next(t, "cancelled")
}
