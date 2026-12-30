package core

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestReceiverFeedbackHeader(t *testing.T) {
	var resources ResourceBudget
	cfg := Config{Resources: &resources}
	h := make(http.Header)
	h.Set(feedbackHeader, "1")
	if cfg.feedbackReply(h) != "" {
		t.Fatal("feedback without receiver consent")
	}
	cfg.ReceiverFeedback = true
	if cfg.feedbackReply(nil) != "" {
		t.Fatal("unsolicited feedback")
	}
	for i, want := range []string{"32", "4", "2", "1"} {
		if err := resources.SetThermal(ThermalLevel(i)); err != nil {
			t.Fatal(err)
		}
		if header := cfg.feedbackReply(h); header != "TailShare-Feedback: 1/"+want+"\r\n" {
			t.Fatal(header)
		}
	}
	h.Add(feedbackHeader, "1")
	if cfg.feedbackReply(h) != "" {
		t.Fatal("ambiguous request")
	}
	for _, v := range []string{"", "1", "1/0", "1/99", "2/1", "1/-1", "1/01", "1/4, 1/1"} {
		h.Set(feedbackHeader, v)
		if readFeedback(h) != 0 {
			t.Fatal(v)
		}
	}
	h.Set(feedbackHeader, "1/1")
	h.Add(feedbackHeader, "1/32")
	if readFeedback(h) != 0 {
		t.Fatal("ambiguous reply")
	}
}

func TestReceiverFeedbackSharedWindow(t *testing.T) {
	var windows streamWindows
	files := []entry{{Total: 1 << 30}}
	a, b := windows.join("peer", 8, files), windows.join("peer", 8, files)
	defer a.leave()
	defer b.leave()
	reserve := func(f *streamFlow) int {
		t.Helper()
		epoch, wait := f.reserve()
		if wait != nil {
			t.Fatal("blocked dispatch")
		}
		return epoch
	}
	hot := blockTiming{feedback: 1}
	cool := blockTiming{feedback: 32, encoded: true}
	epoch := reserve(a)
	reserve(b)
	reserve(a)
	reserve(b)
	if n := a.complete(epoch, chunkSize, hot, true); n != 1 {
		t.Fatal(n)
	}
	if _, wait := b.reserve(); wait == nil {
		t.Fatal("issued additional work while draining")
	}
	for _, f := range []*streamFlow{b, a, b} {
		if n := f.complete(epoch, chunkSize, cool, true); n != 1 {
			t.Fatal("stale ACK restored lanes", n)
		}
	}
	// Fresh ACKs gradually lift the cap even for negligible compressed bodies.
	for lanes := 1; lanes <= 4; lanes++ {
		for range lanes {
			epoch = reserve(b)
			if b.skipCodec != (lanes <= 2) || b.w.lanes != lanes {
				t.Fatal(lanes, b.skipCodec, b.w.lanes)
			}
		}
		if _, wait := a.reserve(); wait == nil {
			t.Fatal("exceeded shared window")
		}
		a.stopWaiting()
		for range lanes {
			b.complete(epoch, chunkSize, cool, true)
		}
	}
	// A temporary hint cannot lift a lower sender-side limit.
	epoch, wait := a.reserveCapped(1)
	if wait != nil || a.w.lanes != 1 {
		t.Fatal("sender cap")
	}
	a.complete(epoch, chunkSize, cool, true)
}

func TestReceiverFeedbackTransfer(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		sender, receiver, recover bool
	}{
		{"enabled", true, true, false}, {"cooling", true, true, true},
		{"sender-disabled", false, true, false}, {"receiver-disabled", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resources ResourceBudget
			var mu sync.Mutex
			var requests int
			a, b := pairConfigured(t, 0, -1, [2]int{4, 4}, func(i int, c *Config) {
				c.Compression = true
				if i == 1 {
					c.ReceiverFeedback = tc.receiver
					c.Resources = &resources
					return
				}
				c.ReceiverFeedback = tc.sender
				c.OnRoute = func(_ string, _ net.Conn, _ bool) {
					// The first request negotiates four streams and compression.
					// Change the budget during the first and sixth PUTs.
					mu.Lock()
					defer mu.Unlock()
					requests++
					switch requests {
					case 2:
						_ = resources.SetThermal(ThermalCritical)
					case 7:
						if tc.recover {
							_ = resources.SetThermal(ThermalNormal)
						}
					}
				}
			})
			const size = 12 * chunkSize
			path := filepath.Join(t.TempDir(), "zeros")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- a.SendFile(ctx, "peer", path, "", "") }()
			if err := b.Accept(b.next(t, "offer").ID); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			received := fileResult(t, b)
			if info, err := os.Stat(received.Path); err != nil || info.Size() != size {
				t.Fatal(info, err)
			}
			var last Event
			for len(a.events) > 0 {
				if ev := <-a.events; ev.Type == "progress" {
					last = ev
				}
			}
			if last.Done != size {
				t.Fatal(last)
			}
			switch {
			case !tc.sender || !tc.receiver:
				if last.PayloadBytes != 0 || last.Window != 4 {
					t.Fatal("changed legacy behavior", last)
				}
			case tc.recover:
				if last.PayloadBytes == 0 || last.PayloadBytes >= 8*chunkSize || last.Window <= 1 {
					t.Fatal("did not recover", last)
				}
			default:
				if last.PayloadBytes < 8*chunkSize || last.Window != 1 {
					t.Fatal("did not drain", last)
				}
			}
		})
	}
}
