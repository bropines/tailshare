package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func streamSlotPair(t *testing.T) (node, node) {
	t.Helper()
	return pairConfigured(t, 0, -1, [2]int{1, 1}, func(i int, c *Config) {
		if i == 1 {
			c.ConsumeStream = func(context.Context, Event, io.Reader) error { return ErrProtocol }
		}
	})
}

func TestPendingStreamAllowsSmallFile(t *testing.T) {
	a, b := streamSlotPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	stream := make(chan error, 1)
	src := strings.NewReader("a")
	go func() { stream <- a.SendStream(ctx, "peer", "a.bin", "application/octet-stream", 1, src) }()
	pending := b.next(t, "offer")
	if pending.Kind != "stream" {
		t.Fatal(pending.Kind)
	}
	path := filepath.Join(t.TempDir(), "tiny.txt")
	if err := os.WriteFile(path, []byte("tiny"), 0600); err != nil {
		t.Fatal(err)
	}
	file := make(chan error, 1)
	go func() { file <- a.SendFile(ctx, "peer", path, "", "") }()
	offer := b.next(t, "offer")
	if offer.Kind != "file" || b.Accept(offer.ID) != nil {
		t.Fatal("missing small file offer")
	}
	select {
	case err := <-file:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("small file blocked by pending stream")
	}
	got := fileResult(t, b)
	data, err := os.ReadFile(got.Path)
	if err != nil || got.Type != "received" || got.ID != offer.ID || string(data) != "tiny" {
		t.Fatal("small file not delivered intact", err)
	}
	if err := b.Reject(pending.ID); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(p7Wait(t, stream), ErrRejected) || src.Len() != 1 {
		t.Fatal("stream consumed without consent")
	}
}

// Occupy the only file slot on each side until *after* stream delivery.
// Waiting here used to outlive the 20 s offer-to-PUT deadline.
func TestSlotAfterConsent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	a, b := gatedStreamPair(t, ctx, [2]int{1, 1}, nil, nil)
	release, err := a.uploads.acquire(ctx, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	b.mu.Lock()
	b.receiving++
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.receiving--
		b.mu.Unlock()
	}()
	done := sendTestStream(ctx, a, "s", strings.NewReader("s"))
	acceptTestStream(t, b, "s")
	checkStreamResult(t, b, "s", done)
	a.streamUploads.assertEmpty(t)
}

// The first consumer can hold its lane without reading the stream. Each
// payload must match its name, including when a reader is reused after busy.
func gatedStreamPair(t *testing.T, ctx context.Context, limits [2]int, started chan<- struct{}, release <-chan struct{}) (node, node) {
	t.Helper()
	return pairConfigured(t, 0, -1, limits, func(i int, c *Config) {
		if i != 1 {
			return
		}
		c.ConsumeStream = func(_ context.Context, ev Event, r io.Reader) error {
			if ev.Name == "first" && started != nil {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			data, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			if string(data) != ev.Name {
				return ErrFile
			}
			return nil
		}
	})
}

func sendTestStream(ctx context.Context, a node, name string, src *strings.Reader) <-chan error {
	done := make(chan error, 1)
	go func() { done <- a.SendStream(ctx, "peer", name, "audio/wav", int64(src.Len()), src) }()
	return done
}

func acceptTestStream(t *testing.T, b node, name string) {
	t.Helper()
	ev := b.next(t, "offer")
	if ev.Kind != "stream" || ev.Name != name {
		t.Fatal(ev)
	}
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
}

func checkStreamResult(t *testing.T, b node, name string, done <-chan error) {
	t.Helper()
	if err := p7Wait(t, done); err != nil {
		t.Fatal(err)
	}
	if got := fileResult(t, b); got.Type != "received" || got.Name != name || got.Done != got.Total {
		t.Fatal(got)
	}
}

// Regression for a50068d. The second offer must not reach the receiver
// until the first stream has finished, even after the legacy 20 s timeout.
func TestSecondStreamBehindFirst(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		delay time.Duration
	}{
		{"one", 1, 0}, {"legacy-deadline", 32, 22 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if testing.Short() && tc.delay != 0 {
				t.Skip("real 20 s receiver deadline")
			}
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			started, release := make(chan struct{}), make(chan struct{})
			a, b := gatedStreamPair(t, ctx, [2]int{1, tc.limit}, started, release)
			first := sendTestStream(ctx, a, "first", strings.NewReader("first"))
			acceptTestStream(t, b, "first")
			p7Wait(t, started)
			second := sendTestStream(ctx, a, "second", strings.NewReader("second"))
			a.streamUploads.waitForQueue(t, 1)
			select {
			case ev := <-b.events:
				t.Fatalf("premature event while first stream was blocked: %+v", ev)
			case <-time.After(tc.delay):
			}
			close(release)
			checkStreamResult(t, b, "first", first)
			acceptTestStream(t, b, "second")
			checkStreamResult(t, b, "second", second)
			a.streamUploads.assertEmpty(t)
		})
	}
}

// A receiver with a lower limit must return busy before reading the
// one-pass source. Completion frees the reservation for another attempt.
func TestStreamReceiverBusyBeforeConsent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	a, b := gatedStreamPair(t, ctx, [2]int{2, 1}, started, release)
	first := sendTestStream(ctx, a, "first", strings.NewReader("first"))
	acceptTestStream(t, b, "first")
	p7Wait(t, started)
	src := strings.NewReader("second")
	busy := sendTestStream(ctx, a, "second", src)
	if err := p7Wait(t, busy); !errors.Is(err, ErrBusy) || src.Len() != len("second") {
		t.Fatal("expected busy with untouched source", err)
	}
	close(release)
	checkStreamResult(t, b, "first", first)
	second := sendTestStream(ctx, a, "second", src)
	acceptTestStream(t, b, "second")
	checkStreamResult(t, b, "second", second)
	a.streamUploads.assertEmpty(t)
}
