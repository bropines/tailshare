package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand"

	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManifestBoundaries(t *testing.T) {
	for _, name := range []string{"", "..", "a/../b", "/a", "a//b", "C:evil", "a\\b", "a. ", "a.", "CON", "PRN.xml", "a/COM¹.txt", "a/\u202e.exe", strings.Repeat("x/", 32) + "y"} {
		if _, err := validateBatch([]entry{{Name: name, Dir: true}}, 1<<40); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for _, pair := range [][2]string{{"x/y", "X/y"}, {"a", "a"}, {"a/b", "a"}, {"a", "a/b"}} {
		list := []entry{{Name: pair[0], MIME: "text/plain", SHA256: digest(nil)}, {Name: pair[1], MIME: "text/plain", SHA256: digest(nil)}}
		if _, err := validateBatch(list, 1<<40); err == nil {
			t.Fatal(pair)
		}
	}
	var m message
	if json.Unmarshal([]byte(`{"entries":[`+strings.Repeat("{},", 4096)+"{}]}"), &m) == nil {
		t.Fatal("unbounded manifest")
	}
	item := entry{Name: "large", Total: 1 << 40, MIME: "application/octet-stream", SHA256: digest(nil)}
	if _, err := validateBatch([]entry{item}, 1<<40); err != nil {
		t.Fatal(err)
	}
	extra := item
	extra.Name = "next"
	extra.Total = 1
	if _, err := validateBatch([]entry{item, extra}, 1<<40); err == nil {
		t.Fatal("over 1 TiB")
	}
}

func TestRestartDuringSparseWrite(t *testing.T) {
	// Simulated writers must use the same canonical inbox keys as the
	// engine, including on macOS where /var resolves to /private/var.
	rawDir := t.TempDir()
	dir, err := filepath.EvalSymlinks(rawDir)
	if err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(dir, "."+digest(nil)+".part")
	if err := os.WriteFile(part, []byte("goodbad"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkpoint(part, 4); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(dir, "."+strings.Repeat("1", 32)+".batch")
	if err := os.Mkdir(batch, 0700); err != nil {
		t.Fatal(err)
	}
	writing.Store(batch, true)
	defer writing.Delete(batch)
	cfg := Config{ReceiveDir: rawDir}
	if err := prepareStorage(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(batch); err != nil {
		t.Fatal("active batch removed")
	}
	if b, _ := os.ReadFile(part); string(b) != "good" {
		t.Fatal("unconfirmed prefix")
	}
	writing.Delete(batch)
	if err := prepareStorage(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(batch); !os.IsNotExist(err) {
		t.Fatal("orphaned batch")
	}
}

func TestP4LinkSchemes(t *testing.T) {
	for _, s := range []string{"tg://resolve?domain=test", "spotify://track/test", "steam://store/42", "discord://channel/test", "zoommtg://zoom.us/join"} {
		if !validLink(s) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"shell://example", "intent://test", "data://test", "javascript://x", "tg://u@host", "steam://", "https://x/\""} {
		if validLink(s) {
			t.Fatal(s)
		}
	}
}

func TestThreePendingBatches(t *testing.T) {
	a, b := pair(t, 0, -1)
	done := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() { done <- a.SendBatch(context.Background(), "peer", []Item{{Name: "empty", Dir: true}}) }()
	}
	ids := []string{}
	for i := 0; i < 3; i++ {
		ids = append(ids, b.next(t, "offer").ID)
	}
	for _, id := range ids {
		if err := b.Accept(id); err != nil {
			t.Fatal(err)
		}
	}
	for range ids {
		ev := b.next(t, "received")
		if st, err := os.Stat(filepath.Join(ev.Path, "empty")); err != nil || !st.IsDir() {
			t.Fatal("empty directory missing")
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

type interrupted struct {
	net.Conn
	left int
}

func (c *interrupted) Write(b []byte) (int, error) {
	c.left -= len(b)
	if c.left <= 0 {
		c.Close()
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

// The file and the link share one receiver event channel. Only progress
// from this exact file may precede the link. A terminal file event here
// must still fail the priority assertion.
func nextDuringFile(t *testing.T, events <-chan Event, file Event, last *int64) Event {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ev := <-events:
			if ev.Type != "progress" {
				return ev
			}
			if ev.ID != file.ID || ev.PeerID != file.PeerID || ev.Kind != file.Kind || ev.Outgoing || ev.Done < *last || ev.Done > file.Total || ev.Total != file.Total || ev.Path != "" {
				t.Fatalf("unexpected progress: %+v", ev)
			}
			*last = ev.Done
		case <-timer.C:
			t.Fatal("link blocked by file")
		}
	}
}

func TestLinkInterleavedWithFileProgress(t *testing.T) {
	file := Event{ID: "big", Kind: "file", Type: "progress", PeerID: "peer", Total: 12, Done: 4}
	events := make(chan Event, 4)
	events <- file
	events <- Event{ID: "url", Kind: "link", Type: "offer"}
	file.Done = 8
	events <- file
	events <- Event{ID: "url", Kind: "link", Type: "received"}
	var last int64
	for i, typ := range []string{"offer", "received"} {
		if ev := nextDuringFile(t, events, file, &last); ev.Type != typ || ev.ID != "url" || last != int64(i+1)*4 {
			t.Fatal(ev, last)
		}
	}
}

func TestP4InterruptAndPriority(t *testing.T) {
	a, b := pair(t, 0, -1)
	data := make([]byte, 3*chunkSize)
	rand.New(rand.NewSource(42)).Read(data) // Ensure the connection reaches the fault threshold.
	dir := t.TempDir()
	big := filepath.Join(dir, "large")
	if err := os.WriteFile(big, data, 0600); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	wrapped := a.cfg.Dial
	cut := make(chan struct{})
	a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
		c, err := wrapped(ctx, id)
		if err == nil && attempts.Add(1) == 2 {
			close(cut)
			return &interrupted{c, 1 << 20}, nil
		}
		return c, err
	}
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	go func() { done <- a.SendFile(WithTag(ctx, "large"), "peer", big, "", "") }()
	offer := b.next(t, "offer")
	if err := b.Accept(offer.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cut:
	case <-ctx.Done():
		t.Fatal("no interruption")
	}
	linkResult := a.send(ctx)
	var last int64
	ev := nextDuringFile(t, b.events, offer, &last)
	if ev.Type != "offer" || ev.Kind != "link" || ev.PeerID != "peer" || ev.ID == "" || ev.URL != "" || b.Accept(ev.ID) != nil {
		t.Fatal("link blocked")
	}
	if delivered := nextDuringFile(t, b.events, offer, &last); delivered.Type != "received" || delivered.ID != ev.ID || delivered.PeerID != ev.PeerID || delivered.Kind != "link" || delivered.URL != link {
		t.Fatal("link missing")
	}
	if err := <-linkResult; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := fileResult(t, b)
	if got.Type != "received" || got.ID != offer.ID {
		t.Fatal(got)
	}
	if buf, err := os.ReadFile(got.Path); err != nil || !bytes.Equal(buf, data) {
		t.Fatal("changed content")
	}
	if p := a.next(t, "progress"); p.Tag != "large" || p.BytesPerSecond <= 0 {
		t.Fatal(p)
	}
}

func TestP4ChunkIntegrityAndReceipt(t *testing.T) {
	a, b := pair(t, 0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	good := []byte("trusted")
	m := message{ID: id, Chunks: true, Kind: "file", Name: "fixture", MIME: "text/plain", Total: int64(len(good)), SHA256: digest(good)}
	offered := make(chan error, 1)
	go func() { offered <- a.exchange(ctx, "peer", "POST", offers, &m, "accepted") }()
	ev := b.next(t, "offer")
	if b.Accept(ev.ID) != nil {
		t.Fatal("accept")
	}
	if err := <-offered; err != nil || !m.Chunks {
		t.Fatal(err)
	}
	put := func(path string, data []byte) error {
		return a.exchange(ctx, "peer", "PUT", chunks+id+path, &message{Total: int64(len(data)), payload: bytes.NewReader(data)}, "stored")
	}
	path := "/0/0/" + m.SHA256
	if put("/0/1/"+m.SHA256, good) == nil || put("/1/0/"+m.SHA256, good) == nil {
		t.Fatal("wrong offset or target")
	}
	if put(path, []byte("changed")) == nil {
		t.Fatal("wrong hash")
	}
	if err := put(path, good); err != nil {
		t.Fatal(err)
	}
	if err := put(path, good); err != nil {
		t.Fatal("lost ack", err)
	}
	for range 2 {
		if err := a.exchange(ctx, "peer", "POST", finish+id, nil, "delivered"); err != nil {
			t.Fatal(err)
		}
	}
	got := fileResult(t, b)
	if got.Type != "received" || got.Done != m.Total {
		t.Fatal(got)
	}
	if data, err := os.ReadFile(got.Path); err != nil || !bytes.Equal(data, good) {
		t.Fatal("corrupt file")
	}
	if len(b.events) != 0 {
		t.Fatal("replayed delivery")
	}
}

func TestAggregateRate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	e := &Engine{cfg: Config{BytesPerSecond: 256 << 10}}
	start := time.Now()
	results := make(chan error, 2)
	for range 2 {
		go func() {
			r := paced{ctx, e, bytes.NewReader(make([]byte, 64<<10)), nil}
			_, err := io.Copy(io.Discard, r)
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) < 470*time.Millisecond {
		t.Fatal("limit not shared")
	}
}
