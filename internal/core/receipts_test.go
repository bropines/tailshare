package core

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func receiptPair(t *testing.T) (node, node) {
	return pairConfigured(t, 0, -1, [2]int{}, func(i int, c *Config) {
		if i == 1 {
			c.ReceiptDir = filepath.Join(t.TempDir(), "journal")
		}
	})
}

// Send the real finish over mTLS and deliberately discard the response.
// Restart with no in-memory state, even removing the published payload
// as a host would after exporting it from the private inbox.
func TestDurableReceiptLostACK(t *testing.T) {
	for _, fast := range []bool{false, true} {
		t.Run(fmt.Sprint("fast=", fast), func(t *testing.T) {
			a, b := receiptPair(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			id, _ := newID()
			data := []byte("receipt fixture")
			hash := digest(data)
			m := message{ID: id, Chunks: true, Kind: "file", Name: "secret-name", MIME: "text/plain", Total: int64(len(data)), SHA256: hash}
			path, suffix := offers, ""
			if fast {
				m.ResumeKey, m.SHA256 = digest([]byte("stable")), ""
				path, suffix = fastOffers, "/"+hash
			}
			offered := make(chan error, 1)
			go func() { offered <- a.exchange(ctx, "peer", "POST", path, &m, "accepted") }()
			if err := b.Accept(b.next(t, "offer").ID); err != nil {
				t.Fatal(err)
			}
			if err := <-offered; err != nil {
				t.Fatal(err)
			}
			pin := a.cfg.Pin("peer")
			if ok, err := a.CheckDelivery(ctx, "peer", pin, id); ok || err != ErrBusy {
				t.Fatal(ok, err)
			}
			if err := a.exchange(ctx, "peer", "PUT", chunks+id+"/0/0/"+hash, &message{Total: m.Total, payload: bytes.NewReader(data)}, "stored"); err != nil {
				t.Fatal(err)
			}
			c, err := a.cfg.Dial(ctx, "peer")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			conn, err := a.secure(ctx, c, "peer", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: tailshare\r\nContent-Length: 0\r\n\r\n", finish+id+suffix); err != nil {
				t.Fatal(err)
			}
			ev := fileResult(t, b)
			if ev.Type != "received" {
				t.Fatal(ev)
			}
			c.Close() // no Read
			if err := os.Remove(ev.Path); err != nil {
				t.Fatal(err)
			}
			if err := b.Close(); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(b.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close()
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go restarted.Serve(ln)
			a.cfg.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
			}
			if ok, err := a.CheckDelivery(ctx, "peer", pin, id); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if ok, err := a.CheckDelivery(ctx, "peer", strings.Repeat("0", 64), id); ok || err != ErrUntrusted {
				t.Fatal(ok, err)
			}
			if ok, err := a.CheckDelivery(ctx, "peer", pin, "../bad"); ok || err != ErrProtocol {
				t.Fatal(ok, err)
			}
			if ok, err := a.CheckDelivery(ctx, "peer", pin, strings.Repeat("0", 32)); ok || err != nil {
				t.Fatal(ok, err)
			}
			for range 2 {
				if err := a.exchange(ctx, "peer", "POST", finish+id+suffix, nil, "delivered"); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.exchange(ctx, "peer", "POST", finish+id+"/"+digest([]byte("wrong")), nil, "delivered"); err == nil {
				t.Fatal("wrong final digest was accepted")
			}
			if err := a.exchange(ctx, "peer", "POST", path, &m, "accepted"); err != ErrBusy {
				t.Fatal("duplicate offer", err)
			}
			if len(b.events) != 0 {
				t.Fatal("replayed delivery")
			}
			p := restarted.receiptPath("peer", b.cfg.Pin("peer"), id)
			raw, err := os.ReadFile(p)
			if err != nil || bytes.Contains(raw, []byte(m.Name)) || bytes.Contains(raw, []byte(id)) {
				t.Fatal("missing or non-private journal", err)
			}
			for _, fields := range [][2]string{{"other", b.cfg.Pin("peer")}, {"peer", strings.Repeat("0", 64)}} {
				if _, found, err := restarted.lookupReceipt(fields[0], fields[1], id); found || err != nil {
					t.Fatal("receipt crossed trust boundary", err)
				}
			}
			if err := os.WriteFile(p, append(raw, '!'), 0600); err != nil {
				t.Fatal(err)
			}
			if ok, err := a.CheckDelivery(ctx, "peer", pin, id); ok || err != ErrFile {
				t.Fatal("corrupt receipt", ok, err)
			}
		})
	}
}

func TestReceiptPublicationRecovery(t *testing.T) {
	_, b := receiptPair(t)
	for _, published := range []bool{false, true} {
		id, _ := newID()
		local, _ := newID()
		o := &offer{peer: "peer", pin: b.cfg.Pin("peer"), localID: local, meta: message{ID: id}}
		dst := filepath.Join(b.cfg.ReceiveDir, local+".bin")
		p, err := b.stageReceipt(o, "", dst)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.lookupReceipt(o.peer, o.pin, id); err != ErrBusy {
			t.Fatal("live stage", err)
		}
		if published {
			if err := os.WriteFile(dst, []byte("published"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		writing.Delete(dirLockKey(p)) // process lost before promoting the pending receipt
		if _, found, err := b.lookupReceipt(o.peer, o.pin, id); found != published || err != nil {
			t.Fatal("ambiguous publication", found, err)
		}
		if _, err := os.Lstat(p + ".pending"); !os.IsNotExist(err) {
			t.Fatal("stale journal")
		}
	}
}

func TestReceiptBounds(t *testing.T) {
	_, b := receiptPair(t)
	dir := b.cfg.ReceiptDir
	for i := range receiptLimit {
		path := filepath.Join(dir, fmt.Sprintf("%064x.receipt", i))
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneReceipts(dir, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(dir)
	if len(files) >= receiptLimit || len(files) == 0 {
		t.Fatal("unbounded", len(files))
	}
	if err := pruneReceipts(dir, time.Now().Add(receiptTTL+time.Minute), false); err != nil {
		t.Fatal(err)
	}
	files, _ = os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("expired")
	}
	cfg := b.cfg
	cfg.ReceiptDir = cfg.ReceiveDir
	if _, err := New(cfg); err == nil {
		t.Fatal("shared inbox")
	}
	cfg.ReceiptDir = "relative"
	if _, err := New(cfg); err == nil {
		t.Fatal("relative journal")
	}
}

func TestReceiptJournalFailureBeforePublish(t *testing.T) {
	a, b := receiptPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	id, _ := newID()
	data := []byte("file must remain private")
	m := message{ID: id, Chunks: true, Kind: "file", Name: "fixture", MIME: "text/plain", Total: int64(len(data)), SHA256: digest(data)}
	offered := make(chan error, 1)
	go func() { offered <- a.exchange(ctx, "peer", "POST", offers, &m, "accepted") }()
	ev := b.next(t, "offer")
	if err := b.Accept(ev.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-offered; err != nil {
		t.Fatal(err)
	}
	if err := a.exchange(ctx, "peer", "PUT", chunks+id+"/0/0/"+m.SHA256, &message{Total: m.Total, payload: bytes.NewReader(data)}, "stored"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.cfg.ReceiptDir); err != nil {
		t.Fatal(err)
	}
	if err := a.exchange(ctx, "peer", "POST", finish+id, nil, "delivered"); err != ErrFile {
		t.Fatal("commit without journal", err)
	}
	if ev := fileResult(t, b); ev.Type != "failed" || ev.Path != "" {
		t.Fatal(ev)
	}
	if _, err := os.Lstat(filepath.Join(b.cfg.ReceiveDir, ev.ID+".bin")); !os.IsNotExist(err) {
		t.Fatal("published despite journal error", err)
	}
	if ok, err := a.CheckDelivery(ctx, "peer", a.cfg.Pin("peer"), id); ok || err != nil {
		t.Fatal(ok, err)
	}
}
