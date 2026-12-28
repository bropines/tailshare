package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBundleDelivery(t *testing.T) {
	a, b := pair(t, 0, -1)
	parts := []Part{
		{"text", "Привет!"}, {"markdown", "**Test**"}, {"html", "<b>Test</b>"}, {"link", "https://example.org"},
		{"contact", "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Test\r\nEND:VCARD\r\n"},
		{"event", "BEGIN:VCALENDAR\nVERSION:2.0\nEND:VCALENDAR"},
		{"location", `{"type":"Point","coordinates":[10,20]}`},
		{"tabs", "https://example.org\r\nhttp://example.net\r\n"},
		{"position", `{"url":"https://example.org","seconds":0}`},
	}
	names := []string{"001-text.txt", "002-markdown.md", "003-html.html.txt", "004-link.txt", "005-contact.vcf", "006-event.ics", "007-location.geojson", "008-tabs.txt", "009-position.json"}
	path := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(path, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if a.SendBundle(ctx, "peer", []Item{{Name: "001-TEXT.txt", Path: path}}, parts) != ErrFile {
		t.Fatal("collision")
	}
	done := make(chan error, 1)
	go func() { done <- a.SendBundle(ctx, "peer", []Item{{Name: "nested/file.bin", Path: path}}, parts) }()
	ev := b.next(t, "offer")
	if ev.Kind != "batch" || ev.Count != len(parts)+1 || ev.Text != "" || ev.URL != "" {
		t.Fatal(ev)
	}
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	got := fileResult(t, b)
	if err := p7Wait(t, done); err != nil {
		t.Fatal(err)
	}
	if got.Type != "received" || got.ID != ev.ID {
		t.Fatal(got)
	}
	for i, name := range append(names, "nested/file.bin") {
		data, err := os.ReadFile(filepath.Join(got.Path, name))
		want := "file"
		if i < len(parts) {
			want = parts[i].Value
		}
		if err != nil || string(data) != want {
			t.Fatal(name, err)
		}
	}
}
func TestPartBounds(t *testing.T) {
	for _, p := range []Part{{"wifi", "test"}, {"text", ""}, {"text", strings.Repeat("x", maxText+1)}, {"location", `{"type":"Point","coordinates":[181,5]}`}, {"location", `{"type":"Point","coordinates":[null,0]}`}, {"position", `{"url":"https://example.org","page":1,"seconds":1}`}, {"tabs", "tg://test"}, {"tabs", strings.Repeat("https://example.org\n", 257)}, {"link", "file:///tmp/test"}, {"contact", "BEGIN:VCARD"}, {"event", "test"}} {
		if ValidateParts([]Part{p}) == nil {
			t.Fatal(p.Kind)
		}
	}
	many := make([]Part, 129)
	for i := range many {
		many[i] = Part{"text", "x"}
	}
	if ValidateParts(nil) == nil || ValidateParts(many) == nil || ValidateParts(many[:128]) != nil {
		t.Fatal("part count")
	}
	for i := range many[:17] {
		many[i].Value = strings.Repeat("x", maxText)
	}
	if ValidateParts(many[:17]) == nil || ValidateParts(many[:16]) != nil {
		t.Fatal("part size")
	}
}
func TestRejectAmbiguousWiFi(t *testing.T) {
	for _, s := range []string{`{"ssid":"demo","security":"WPA2","security":"open"}`, `{"ssid":"demo","Security":"open"}`, `{"ssid":"demo","security":"open","hidden":null}`, `{"ssid":"demo","security":"open","password":"invalid"}`} {
		if _, err := ParseWiFi([]byte(s)); err != ErrProtocol {
			t.Fatal("invalid network")
		}
	}
}
func TestStreamCloseWhileQueued(t *testing.T) {
	a, b := streamSlotPair(t)
	for i := 0; i < a.cfg.MaxStreams; i++ {
		release, err := a.uploads.acquire(context.Background(), a.cfg.MaxStreams, false)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	done := make(chan error, 1)
	go func() {
		done <- a.SendStream(context.Background(), "peer", "a.bin", "application/octet-stream", 1, strings.NewReader("a"))
	}()
	offer := b.next(t, "offer")
	if offer.Kind != "stream" || b.Accept(offer.ID) != nil {
		t.Fatal("stream offer not accepted")
	}
	deadline := time.Now().Add(time.Second)
	for {
		a.uploads.mu.Lock()
		queued := a.uploads.large.Len() > 0
		a.uploads.mu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not queued")
		}
		time.Sleep(time.Millisecond)
	}
	a.Close()
	if p7Wait(t, done) == nil || len(b.events) != 0 {
		t.Fatal("queued stream started after close")
	}
}
