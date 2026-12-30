package core

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestText(t *testing.T) {
	a, b := pair(t, 0, -1)
	for _, s := range []string{"строка\nвторая 🙂", strings.Repeat("&", maxText)} {
		ch := make(chan error, 1)
		go func() { ch <- a.SendText(context.Background(), "peer", s) }()
		ev := b.next(t, "offer")
		if ev.Kind != "text" || ev.Text != "" || ev.Total != int64(len(s)) {
			t.Fatal("text preview or invalid metadata")
		}
		if err := b.Accept(ev.ID); err != nil {
			t.Fatal(err)
		}
		if got := b.next(t, "received"); got.Text != s || got.URL != "" {
			t.Fatal("wrong content")
		}
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{"", "x\x00", strings.Repeat("x", maxText+1)} {
		if a.SendText(context.Background(), "peer", s) == nil {
			t.Fatal("bad text accepted")
		}
	}
}

func fileResult(t *testing.T, b node) Event {
	t.Helper()
	var last int64
	for {
		select {
		case ev := <-b.events:
			if ev.Type != "progress" {
				return ev
			}
			if ev.Done < last || ev.Done > ev.Total || ev.Path != "" {
				t.Fatal("bad progress")
			}
			last = ev.Done
		case <-time.After(4 * time.Second):
			t.Fatal("missing result")
		}
	}
}

func TestFileAndResume(t *testing.T) {
	for _, test := range []string{"empty", "image", "large", "resume", "corrupt", "reject", "legacy-resume", "legacy-corrupt"} {
		t.Run(test, func(t *testing.T) {
			a, b := pair(t, 0, -1)
			legacy := strings.HasPrefix(test, "legacy-")
			a.cfg.DisableFastFiles = legacy
			test = strings.TrimPrefix(test, "legacy-")
			content := bytes.Repeat([]byte("abc"), 512<<10)
			if test == "empty" {
				content = nil
			}
			file := filepath.Join(t.TempDir(), "input")
			if err := os.WriteFile(file, content, 0600); err != nil {
				t.Fatal(err)
			}
			name := "пример.txt"
			media := "text/plain"
			kind := "file"
			if test == "image" {
				name = "img.png"
				media = "image/png"
				kind = "image"
			}
			done := make(chan error, 1)
			go func() { done <- a.SendFile(context.Background(), "peer", file, name, media) }()
			ev := b.next(t, "offer")
			if ev.Kind != kind || ev.Name != name || ev.Path != "" || ev.Total != int64(len(content)) {
				t.Fatal(ev)
			}
			var partial string
			if test == "resume" || test == "corrupt" {
				b.mu.Lock()
				for _, o := range b.pending {
					if legacy && o.meta.SHA256 != digest(content) || !legacy && o.meta.ResumeKey == "" {
						t.Error("wrong offer mode")
					}
					partial = b.partPath(o)
				}
				b.mu.Unlock()
				prefix := bytes.Clone(content[:1000000])
				if test == "corrupt" {
					prefix[0] ^= 1
				}
				if err := os.WriteFile(partial, prefix, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if test == "reject" {
				if err := b.Reject(ev.ID); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != ErrRejected {
					t.Fatal(err)
				}
				files, _ := os.ReadDir(b.cfg.ReceiveDir)
				if len(files) != 0 {
					t.Fatal("wrote data on rejection")
				}
				return
			}
			if err := b.Accept(ev.ID); err != nil {
				t.Fatal(err)
			}
			got := fileResult(t, b)
			err := <-done
			if test == "corrupt" {
				if got.Type != "failed" || err == nil {
					t.Fatal("corrupt content delivered")
				}
				if _, err := os.Stat(partial); !os.IsNotExist(err) {
					t.Fatal("corrupt partial kept")
				}
				return
			}
			if err != nil || got.Type != "received" || got.ID != ev.ID || filepath.Dir(got.Path) != b.cfg.ReceiveDir || filepath.Base(got.Path) == name {
				t.Fatalf("%v %v", err, got)
			}
			if test == "resume" {
				if legacy {
					a.next(t, "hashing")
				}
				progress := a.next(t, "progress")
				if !progress.Outgoing || progress.Done <= 1000000 {
					t.Fatal("did not resume")
				}
			}
			data, err := os.ReadFile(got.Path)
			if err != nil || !bytes.Equal(data, content) {
				t.Fatal("bad file")
			}
		})
	}
}
func TestIncomingInterruption(t *testing.T) {
	a, b := pair(t, 0, -1)
	content := bytes.Repeat([]byte("prefix"), 10000)
	id, _ := newID()
	m := message{ID: id, Kind: "file", Name: "data", MIME: "application/octet-stream", Total: int64(len(content)), SHA256: digest(content)}
	o, err := b.proposeMessage("peer", m)
	if err != nil {
		t.Fatal(err)
	}
	ev := b.next(t, "offer")
	if err = b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	reader, writer := net.Pipe()
	defer writer.Close()
	defer reader.Close()
	result := make(chan error, 1)
	go func() { result <- b.receiveFile("peer", id, reader, m.Total, reader) }()
	if _, err := writer.Write(content[:33000]); err != nil {
		t.Fatal(err)
	}
	b.next(t, "progress")
	if err = b.Cancel(ev.ID); err != nil {
		t.Fatal(err)
	}
	if <-result == nil {
		t.Fatal("cancel delivered")
	}
	b.next(t, "cancelled")
	if got := b.resumeOffset(o); got != 33000 {
		t.Fatal(got)
	}
	f := filepath.Join(t.TempDir(), "data")
	if err = os.WriteFile(f, content, 0600); err != nil {
		t.Fatal(err)
	}
	go func() { result <- a.SendFile(context.Background(), "peer", f, "data", m.MIME) }()
	next := b.next(t, "offer")
	if next.ID == ev.ID || b.Accept(next.ID) != nil {
		t.Fatal("stale offer")
	}
	if got := fileResult(t, b); got.Type != "received" {
		t.Fatal(got)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
func TestInvalidMetadata(t *testing.T) {
	_, b := pair(t, 0, -1)
	for _, name := range []string{"../test", "x\\y", "a:b", "\u202edoc", " ", "..", strings.Repeat("z", 241)} {
		id, _ := newID()
		m := message{Kind: "file", ID: id, Name: name, Total: 1, SHA256: digest(nil), MIME: "application/octet-stream"}
		if _, err := b.proposeMessage("peer", m); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if err := b.receiveFile("peer", "invalid", strings.NewReader(""), 0, nil); err != ErrOffer {
		t.Fatal(err)
	}
}

func TestCloseWithFileInFlight(t *testing.T) {
	_, b := pair(t, 0, -1)
	id, _ := newID()
	m := message{ID: id, Kind: "file", Name: "archive", MIME: "application/octet-stream", Total: 4096, SHA256: digest(nil)}
	if _, err := b.proposeMessage("peer", m); err != nil {
		t.Fatal(err)
	}
	ev := b.next(t, "offer")
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	r, w := net.Pipe()
	defer r.Close()
	defer w.Close()
	done := make(chan error, 1)
	go func() { done <- b.receiveFile("peer", id, r, m.Total, r) }()
	if _, err := w.Write([]byte("abcd")); err != nil {
		t.Fatal(err)
	}
	b.next(t, "progress")
	b.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("closed engine completed upload")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reader leaked")
	}
}

func TestInboxBudgetAndExpiry(t *testing.T) {
	d := t.TempDir()
	old := filepath.Join(d, "."+digest([]byte("a"))+".part")
	keep := filepath.Join(d, "other.part")
	for _, p := range []string{old, keep} {
		if err := os.WriteFile(p, []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-8 * 24 * time.Hour)
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{ReceiveDir: d, MaxInboxBytes: 10}
	if err := prepareStorage(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("expired temp file kept")
	}
	engine := &Engine{cfg: cfg}
	defer engine.release("one")
	if !engine.reserve("one", 6) || engine.reserve("two", 2) {
		t.Fatal("wrong quota arithmetic")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("unrelated file removed")
	}
}

func TestSharedInboxAdmission(t *testing.T) {
	dir := t.TempDir()
	engines := []*Engine{{cfg: Config{ReceiveDir: dir, MaxInboxBytes: 10}}, {cfg: Config{ReceiveDir: dir, MaxInboxBytes: 10}}}
	results := make(chan int, 2)
	start := make(chan struct{})
	names := []string{".lan.part", ".tailnet.part"}
	for i, e := range engines {
		go func() {
			<-start
			if e.reserve(names[i], 7) {
				results <- i
			} else {
				results <- -1
			}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if (a < 0) == (b < 0) {
		t.Fatal("expected only one concurrent reservation", a, b)
	}
	winner := max(a, b)
	other := 1 - winner
	if err := os.WriteFile(filepath.Join(dir, names[winner]), []byte("12"), 0600); err != nil {
		t.Fatal(err)
	}
	if !engines[other].reserve(names[other], 3) {
		t.Fatal("double counted active partial")
	}
	engines[other].release(names[other])
	engines[winner].release(names[winner])
	if !engines[other].reserve(names[other], 8) {
		t.Fatal("release lost capacity")
	}
	engines[other].release(names[other])
	if engines[other].reserve(names[other], 9) {
		t.Fatal("partial ignored after release")
	}
	independent := &Engine{cfg: Config{ReceiveDir: t.TempDir(), MaxInboxBytes: 10}}
	if !independent.reserve("item", 10) {
		t.Fatal("independent directory affected")
	}
	independent.release("item")
}
