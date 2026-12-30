package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func fixture(t *testing.T, c config) (uint64, *instance) {
	t.Helper()
	h, code := open(encode(t, c))
	if code != ok {
		t.Fatalf("open %d", code)
	}
	t.Cleanup(func() { shutdown(h) })
	return h, lookup(h)
}
func pair(t *testing.T, rate int64, badPin bool) (*instance, *instance) {
	dir := t.TempDir()
	a := config{Profile: filepath.Join(dir, "a"), Rate: rate}
	bootstrap, s := fixture(t, a)
	pin := s.pin
	if shutdown(bootstrap) != ok {
		t.Fatal("bootstrap")
	}
	_, b := fixture(t, config{Profile: filepath.Join(dir, "b"), Listen: "127.0.0.1:0", Peers: []peer{{ID: "a", Pin: pin, Address: "127.0.0.1:0"}}})
	pin = b.pin
	if badPin {
		pin = strings.Repeat("0", 64)
	}
	a.Peers = []peer{{ID: "b", Pin: pin, Address: b.address}}
	_, s = fixture(t, a)
	return s, b
}
func wait(t *testing.T, s *instance, kind string) *event {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		r := s.call([]byte(`{"op":"poll","timeout_ms":1000}`))
		if r.Code == "timeout" {
			continue
		}
		if r.Code != "ok" {
			t.Fatal(r.Code)
		}
		if r.Event.Type == kind {
			return r.Event
		}
		if r.Event.Type == "failed" {
			t.Fatalf("waiting for %s got %s", kind, r.Event.Code)
		}
	}
	t.Fatal("missing", kind)
	return nil
}

func TestEmbeddedFileAndConsent(t *testing.T) {
	a, b := pair(t, 0, false)
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture")
	body := bytes.Repeat([]byte{22, 33, 44}, 2<<20)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	tx := a.call(encode(t, request{Op: "send", Kind: "file", Path: path, Peer: "b"}))
	if tx.Code != "ok" {
		t.Fatal(tx)
	}
	o := wait(t, b, "offer")
	if o.Name != "fixture" || o.Total != int64(len(body)) || o.Path != "" {
		t.Fatal(o)
	}
	if r := b.call(encode(t, request{Op: "accept", ID: o.ID})); r.Code != "ok" {
		t.Fatal(r)
	}
	received := wait(t, b, "received")
	if data, err := os.ReadFile(received.Path); err != nil || !bytes.Equal(body, data) {
		t.Fatal("file differs", err)
	}
	if sent := wait(t, a, "sent"); sent.ID != tx.ID || sent.Code != "ok" {
		t.Fatal(sent)
	}
}
func TestEmbeddedPin(t *testing.T) {
	a, b := pair(t, 0, true)
	tx := a.call([]byte(`{"op":"send","peer":"b","kind":"text","text":"private"}`))
	if tx.Code != "ok" {
		t.Fatal(tx)
	}
	if ev := wait(t, a, "failed"); ev.Code != "untrusted" {
		t.Fatal(ev)
	}
	if r := b.call([]byte(`{"op":"poll"}`)); r.Code != "timeout" {
		t.Fatal(r)
	}
}
func TestEmbeddedCancel(t *testing.T) {
	for _, op := range []string{"cancel", "discard"} {
		t.Run(op, func(t *testing.T) {
			a, b := pair(t, 128<<10, false)
			path := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(path, make([]byte, 6<<20), 0600); err != nil {
				t.Fatal(err)
			}
			tx := a.call(encode(t, request{Op: "send", Peer: "b", Kind: "file", Path: path}))
			offer := wait(t, b, "offer")
			if r := b.call(encode(t, request{Op: "accept", ID: offer.ID})); r.Code != "ok" {
				t.Fatal(r)
			}
			wait(t, b, "accepted")
			if r := a.call(encode(t, request{Op: op, ID: tx.ID})); r.Code != "ok" {
				t.Fatal(r)
			}
			if e := wait(t, a, "cancelled"); e.ID != tx.ID {
				t.Fatal(e)
			}
		})
	}
}
func TestEmbeddedClose(t *testing.T) {
	c := config{Profile: filepath.Join(t.TempDir(), "profile")}
	h, s := fixture(t, c)
	if _, code := open(encode(t, c)); code != busy {
		t.Fatal(code)
	}
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if r := s.call([]byte(`{"op":"poll","timeout_ms":60000}`)); r.Code != "closed" {
				t.Error(r)
			}
		})
	}
	if shutdown(h) != ok || lookup(h) != nil || shutdown(h) != closed {
		t.Fatal("reused handle")
	}
	wg.Wait()
	h2, s2 := fixture(t, c)
	if h == h2 || s.pin != s2.pin {
		t.Fatal("identity changed or reused handle")
	}
}
func TestEmbeddedValidation(t *testing.T) {
	c := config{Profile: filepath.Join(t.TempDir(), "profile")}
	for _, bad := range []string{`{"profile":"relative"}`, `{"profile":"/x","streams":1,"ſtreams":2}`, `{"profile":"/x","eco":false,"eco":true}`, `{"profile":"/x","Eco":false}`, `{"profile":"/x","listen":"0.0.0.0:0"}`, `{"profile":"/x","listen":"host:123"}`, `{"profile":"/x","accept_all":true}`} {
		if _, code := open([]byte(bad)); code != invalid {
			t.Fatal(bad, code)
		}
	}
	p := peer{ID: "a", Pin: strings.Repeat("1", 64), Address: "127.0.0.1:0"}
	c.Peers = []peer{p, {ID: "b", Pin: strings.Repeat("2", 64), Address: "127.0.0.1:2"}}
	if _, code := open(encode(t, c)); code != invalid {
		t.Fatal("ambiguous address")
	}
	c.Peers = nil
	_, s := fixture(t, c)
	for _, bad := range []string{`{"op":"discard","id":""}`, `{"op":"accept","id":"unknown"}`, `{"op":"poll","timeout_ms":-1}`, `{"op":"status","op":"status"}`, `{"op":"status"}{}`} {
		if r := s.call([]byte(bad)); r.Code == "ok" {
			t.Fatal("accepted", bad)
		}
	}
}
func TestEmbeddedEventPressure(t *testing.T) {
	_, s := fixture(t, config{Profile: filepath.Join(t.TempDir(), "profile")})
	for i := range 65 {
		s.notify(ts.Event{Type: "offer", ID: fmt.Sprint(i)})
	}
	if r := s.call([]byte(`{"op":"poll"}`)); r.Code != "overflow" {
		t.Fatal(r)
	}
	for i := range 65 {
		s.notify(ts.Event{Type: "received", ID: fmt.Sprint(i)})
	}
	for _, kind := range []string{"offer", "received"} {
		for i := range 64 {
			ev := wait(t, s, kind)
			if ev.ID != fmt.Sprint(i) {
				t.Fatal(ev)
			}
		}
	}
}

func TestEmbeddedIdentityNotSendable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	_, s := fixture(t, config{Profile: dir})
	key := filepath.Join(dir, "identity.pem")
	if err := s.sendFile(s.ctx, request{Path: key}); err != ts.ErrFile {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "public.bin")
	if err := os.Link(key, alias); err != nil {
		t.Skip(err)
	}
	if err := s.sendFile(s.ctx, request{Path: alias}); err != ts.ErrFile {
		t.Fatal(err)
	}
}
