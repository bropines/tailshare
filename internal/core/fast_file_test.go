package core

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFastOfferBeforeFirstRead(t *testing.T) {
	a, b := pair(t, 0, -1)
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = f.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(WithTag(context.Background(), "fast"), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	start := time.Now()
	go func() { result <- a.SendOpenFile(ctx, "peer", f, "test.bin", "") }()
	offer := b.next(t, "offer")
	t.Log("1 GiB sparse file, time to offer", time.Since(start))
	pos, err := f.Seek(0, io.SeekCurrent)
	if err != nil || pos != 0 || offer.Total != 1<<30 {
		t.Fatal(pos, err, offer)
	}
	if err = b.Reject(offer.ID); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != ErrRejected || len(a.events) != 0 {
		t.Fatal(err)
	}
	if pos, err = f.Seek(0, io.SeekCurrent); err != nil || pos != 0 {
		t.Fatal(pos, err)
	}
	if files, err := os.ReadDir(b.cfg.ReceiveDir); err != nil || len(files) != 0 {
		t.Fatal("rejected offer wrote files")
	}
}
func TestPrehashPerCall(t *testing.T) {
	a, b := pair(t, 0, -1)
	src := hashFixture(t, []byte("hello"))
	ctx := WithTag(context.Background(), "job")
	for _, legacy := range []bool{true, false} {
		result := make(chan error, 1)
		send := a.SendOpenFile
		if legacy {
			send = a.SendOpenFilePrehashed
		}
		go func() { result <- send(ctx, "peer", src.file, "x", "") }()
		if legacy {
			ev := a.next(t, "hashing")
			if !ev.Outgoing || ev.Tag != "job" || ev.Total != 5 {
				t.Fatal(ev)
			}
		}
		ev := b.next(t, "offer")
		if err := b.Accept(ev.ID); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if ev := a.next(t, "progress"); ev.Tag != "job" || ev.Done != 5 {
			t.Fatal(ev)
		}
		if ev := fileResult(t, b); ev.Type != "received" {
			t.Fatal(ev)
		}
	}
}

func TestFastFinishDigest(t *testing.T) {
	for _, wrong := range []bool{true, false} {
		a, b := pair(t, 0, -1)
		id, _ := newID()
		data := []byte("payload")
		m := message{ID: id, Chunks: true, Kind: "file", Name: "fixture", MIME: "text/plain", Total: int64(len(data)), ResumeKey: digest([]byte("resume"))}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- a.exchange(ctx, "peer", "POST", fastOffers, &m, "accepted") }()
		if err := b.Accept(b.next(t, "offer").ID); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if err := a.exchange(ctx, "peer", "PUT", chunks+id+"/0/0/"+digest(data), &message{Total: m.Total, payload: bytes.NewReader(data)}, "stored"); err != nil {
			t.Fatal(err)
		}
		commit := func(suffix string) error { return a.exchange(ctx, "peer", "POST", finish+id+suffix, nil, "delivered") }
		for _, bad := range []string{"", "/", "/bad", "/" + strings.Repeat("Z", 64)} {
			if commit(bad) == nil {
				t.Fatal("unverified commit", bad)
			}
		}
		sum := digest(data)
		if wrong {
			sum = digest(nil)
		}
		for range 2 {
			if err := commit("/" + sum); (err != nil) != wrong {
				t.Fatal("bad receipt", err)
			}
		}
		if commit("/"+digest([]byte("different"))) == nil {
			t.Fatal("receipt not bound to digest")
		}
		ev := fileResult(t, b)
		if wrong {
			if ev.Type != "failed" || ev.Path != "" {
				t.Fatal(ev)
			}
			if files, _ := filepath.Glob(filepath.Join(b.cfg.ReceiveDir, "*.bin")); len(files) != 0 {
				t.Fatal("committed corrupt file")
			}
		} else if ev.Type != "received" {
			t.Fatal(ev)
		}
	}
}

func TestFastSourceChangedBeforeCommit(t *testing.T) {
	a, b := pairLimits(t, 0, -1, [2]int{1, 1})
	src := hashFixture(t, make([]byte, chunkSize+1))
	var changed bool
	a.cfg.Event = func(ev Event) {
		if ev.Type == "progress" && !changed {
			changed = true
			if err := src.file.Truncate(1); err != nil {
				t.Error(err)
			}
		}
	}
	result := make(chan error, 1)
	go func() { result <- a.SendOpenFile(context.Background(), "peer", src.file, "payload", "") }()
	if err := b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != ErrFile || !changed {
		t.Fatal(err)
	}
	if ev := fileResult(t, b); ev.Type == "received" {
		t.Fatal(ev)
	}
}

// Simulate only the first response of an older server. All subsequent requests
// go through the ordinary mTLS listener and must produce exactly one offer.
func TestFastFallbackRequiresExplicitUnsupportedPath(t *testing.T) {
	for _, mode := range []string{"invalid", "disconnect", "rejected", "busy", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			a, b := pair(t, 0, -1)
			f := hashFixture(t, []byte("hello")).file
			ctx, cancel := context.WithTimeout(WithTag(context.Background(), "old"), 5*time.Second)
			defer cancel()
			dial := a.cfg.Dial
			var first atomic.Bool
			served := make(chan error, 1)
			a.cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
				if !first.CompareAndSwap(false, true) {
					return dial(ctx, id)
				}
				x, y := net.Pipe()
				go func() {
					defer y.Close()
					served <- func() error {
						y.SetDeadline(time.Now().Add(4 * time.Second))
						c, err := b.secure(ctx, y, "peer", true)
						if err != nil {
							return err
						}
						req, err := http.ReadRequest(bufio.NewReader(c))
						if err != nil {
							return err
						}
						var m message
						if req.RequestURI != fastOffers || readJSON(req.Body, req.ContentLength, 2048, &m) != nil || m.SHA256 != "" || !validDigest(m.ResumeKey) {
							return ErrProtocol
						}
						if mode == "disconnect" {
							return nil
						}
						body := fmt.Sprintf(`{"protocol":1,"state":%q}`, mode)
						if mode == "malformed" {
							body = "{"
						}
						_, err = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
						return err
					}()
				}()
				return x, nil
			}
			done := make(chan error, 1)
			go func() { done <- a.SendOpenFile(ctx, "peer", f, "file", "") }()
			if err := <-served; err != nil {
				t.Fatal(err)
			}
			if mode == "invalid" {
				ev := a.next(t, "hashing")
				if ev.Tag != "old" || !ev.Outgoing {
					t.Fatal(ev)
				}
				if err := b.Accept(b.next(t, "offer").ID); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if ev := fileResult(t, b); ev.Type != "received" || len(b.events) > 0 {
					t.Fatal(ev)
				}
			} else if err := <-done; err == nil || len(a.events) != 0 || len(b.events) != 0 {
				t.Fatalf("unexpected replay: %v", err)
			}
		})
	}
}
