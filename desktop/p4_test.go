package main

import (
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bropines/tailshare"
)

func TestPrioritiesAndCancellation(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "tiny")
	if err := os.WriteFile(small, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	mini, err := gather("peer", []string{small}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q := scheduler{pending: []job{{cmd: "files"}, {cmd: "folder"}, {cmd: "files"}, {cmd: "folder"}}}
	for range 3 {
		if q.next(ctx) == nil {
			t.Fatal("parallel send blocked")
		}
	}
	if q.next(ctx) != nil {
		t.Fatal("fourth bulk job started")
	}
	q.pending = append(q.pending, mini)
	fast := q.next(ctx)
	if fast == nil || fast.value != small {
		t.Fatal("small files blocked")
	}
	q.pending = append(q.pending, job{cmd: "send"})
	msg := q.next(ctx)
	if msg == nil || msg.cmd != "send" {
		t.Fatal("link blocked")
	}
	if q.get(msg.tag) != msg || q.get(fast.tag) != fast {
		t.Fatal("tag collision")
	}
	q.finishJob(msg)
	if !errors.Is(msg.ctx.Err(), context.Canceled) || fast.ctx.Err() != nil {
		t.Fatal("wrong job cancelled")
	}
	q.cancelAll()
	if len(q.pending) > 0 || !errors.Is(fast.ctx.Err(), context.Canceled) {
		t.Fatal("cancel failed")
	}
}

func TestDirectTree(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tree")
	if err := os.MkdirAll(filepath.Join(dir, "nested", "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "nested", "file")
	if err := os.WriteFile(file, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	j, err := makeFolderJob("peer", dir)
	if err != nil {
		t.Fatal(err)
	}
	err = j.withManifest(context.Background(), func(items []tailshare.Item) error {
		if len(items) != 4 || items[0].Name != "tree" || !items[0].Dir || items[2].Name != "tree/nested/empty" || !items[2].Dir || items[3].Name != "tree/nested/file" {
			t.Fatalf("bad manifest %+v", items)
		}
		f, err := items[3].Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil || string(data) != "first" {
			t.Fatal("wrong file", err)
		}
		if err = os.WriteFile(file, []byte("changed"), 0600); err != nil {
			return err
		}
		if f, err = items[3].Open(); err == nil {
			f.Close()
			t.Fatal("changed entry opened")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "export")
	if err = exportBatch(dir, dst); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dst, "nested", "empty")); err != nil {
		t.Fatal(err)
	}
	if err = exportBatch(dir, dst); err == nil {
		t.Fatal("overwriting batch")
	}
	if err = os.Symlink(file, filepath.Join(dir, "link")); err == nil {
		if j.withManifest(context.Background(), func([]tailshare.Item) error { return nil }) == nil {
			t.Fatal("followed symlink")
		}
		if exportBatch(dir, dst+"-2") == nil {
			t.Fatal("exported symlink")
		}
	}
}

func TestClipboardAndSettings(t *testing.T) {
	j, err := clipboardPNG("id", func(w io.Writer) error { return png.Encode(w, image.NewRGBA(image.Rect(0, 0, 2, 2))) })
	if err != nil {
		t.Fatal(err)
	}
	defer j.cleanup()
	second, err := importPNG("id", j.value)
	if err != nil {
		t.Fatal(err)
	}
	defer second.cleanup()
	j.cleanup()
	if _, err := os.Stat(second.value); err != nil {
		t.Fatal(err)
	}
	q := scheduler{pending: []job{second}}
	q.clear()
	if _, err := os.Stat(second.value); !os.IsNotExist(err) {
		t.Fatal("clipboard file retained")
	}
	dir := t.TempDir()
	p, err := loadSettings(dir)
	if err != nil || p.Quota != 8<<30 || p.Rate != 0 {
		t.Fatal(p, err)
	}
	p.Quota, p.Rate = 1<<40, 64<<10
	if err = p.save(dir); err != nil {
		t.Fatal(err)
	}
	s, err := loadSettings(dir)
	if err != nil || s.Quota != p.Quota || s.Rate != p.Rate {
		t.Fatal(s, err)
	}
	for _, bad := range []settings{{Quota: -1}, {Quota: 1 << 40, Rate: 100}, {Quota: 9 << 40}, {Quota: 8 << 30, Rate: -1}} {
		if bad.save(dir) == nil {
			t.Fatal("bad settings accepted")
		}
	}
}

func TestOpenLinkPolicy(t *testing.T) {
	for _, s := range []string{"https://example.org/a?b=1&c=2", "TG://resolve?domain=test", "steam://store/42", "discord://channel/test", "zoommtg://zoom.us/join", "spotify://track/test"} {
		if linkScheme(s) == "" {
			t.Error("allowed link rejected", s)
		}
	}
	for _, s := range []string{"file:///c:/windows", "javascript://x", "data://x", "shell://x", "cmd.exe", "http://test/%0a", "http://test/%0D", "tg://test/%00", "http://test/\" -flag", "https://me:password@test", "http://test/\n", "tg://test/\\", "https://test/\u202e", "https://" + strings.Repeat("x", 16<<10)} {
		if linkScheme(s) != "" {
			t.Error("unsafe address accepted", s)
		}
	}
}

func TestBridgeProgressMetadata(t *testing.T) {
	m := eventMessage(tailshare.Event{ID: "wire", Tag: "out-1", Outgoing: true, Count: 4, BytesPerSecond: 1024, ETASeconds: 30})
	if m["id"] != "out-1" || m["count"] != 4 || m["speed"] != int64(1024) || m["eta"] != int64(30) {
		t.Fatal(m)
	}
}

func TestRetryHistory(t *testing.T) {
	c := &console{out: io.Discard, pins: &pinStore{pins: map[string]string{"peer": "pin"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // inspect the explicit queue without running the network worker
	for i := range 18 {
		a := &outgoing{tag: string(rune('a' + i)), cancel: cancel, job: job{cmd: "file", id: "peer", pin: "pin", value: "test"}}
		c.finish(ctx, result{a, "Failed", tailshare.ErrRejected})
	}
	if len(c.failures) != 16 || c.failures[15].tag != "c" || len(c.pending) != 0 {
		t.Fatal("unbounded or automatic retry")
	}
	if err := c.transfer(ctx, []string{"retry", "a"}); err == nil {
		t.Fatal("evicted retry")
	}
	if err := c.transfer(ctx, []string{"retry", "d"}); err != nil || len(c.pending) != 1 || len(c.failures) != 15 {
		t.Fatal(err)
	}
	c.pins.pins["peer"] = "changed"
	if err := c.transfer(ctx, []string{"retry"}); !errors.Is(err, tailshare.ErrUntrusted) {
		t.Fatal("retry accepted a new pin")
	}
	c.recordFailure(&outgoing{tag: "clip", job: job{cmd: "clipboard", value: "secret"}}, errors.New("secret"))
	if f := c.failures[0]; f.retry != nil || strings.Contains(f.reason+f.label, "secret") {
		t.Fatal("clipboard retained")
	}
	removed := false
	a := &outgoing{tag: "png", cancel: cancel, job: job{cmd: "file", value: "secret", remove: func() { removed = true }}}
	err := a.send(nil, c.pins)
	c.finish(ctx, result{a, "Failed", err})
	if !removed || c.failures[0].retry != nil {
		t.Fatal("clipboard image retained")
	}
	c.clear()
	if len(c.failures) != 0 || len(c.pending) != 0 {
		t.Fatal("clear")
	}
}

func TestProgressWaitsForVerification(t *testing.T) {
	e := tailshare.Event{Type: "progress", Total: 10 << 30, Done: 10 << 30, BytesPerSecond: 25 << 20}
	if !strings.Contains(rateText(e), "Проверка") {
		t.Fatal(rateText(e))
	}
	e.Outgoing = true
	if !strings.Contains(rateText(e), "Ожидание") {
		t.Fatal(rateText(e))
	}
	e.Done--
	if !strings.Contains(rateText(e), "/с") {
		t.Fatal(rateText(e))
	}
}
