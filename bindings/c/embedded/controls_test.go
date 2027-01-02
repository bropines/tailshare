// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func extendedPair(t *testing.T, quic, auto bool) (uint64, *instance, *instance) {
	t.Helper()
	dir := t.TempDir()
	const policy = `{"version":1,"default":"deny","devices":{"other":{"send":["text","file","batch","stream","wifi"],"receive":["text","file","batch","stream","wifi"]}}}`
	a := config{Profile: filepath.Join(dir, "a"), ACL: policy, QUIC: quic, OutboxQuota: 1 << 20, AutoRun: auto, WiFi: true}
	h, tmp := fixture(t, a)
	shutdown(h)
	_, b := fixture(t, config{Profile: filepath.Join(dir, "b"), ACL: policy, WiFi: true, ReceiveStreams: true, Listen: "127.0.0.1:0", QUIC: quic, Peers: []peer{{ID: "other", Pin: tmp.pin, Address: "127.0.0.1:0"}}})
	a.Peers = []peer{{ID: "other", Pin: b.pin, Address: b.address}}
	if !quic {
		a.Parallel = true
		a.Routes = []routeConfig{{Name: "local", Peer: "other", Address: b.address}}
	}
	h, s := fixture(t, a)
	return h, s, b
}
func execute(t *testing.T, s *instance, q any) result {
	t.Helper()
	r := s.call(encode(t, q))
	if r.Code != "ok" {
		t.Fatalf("%T: %s", q, r.Code)
	}
	return r
}
func approveTransfer(t *testing.T, s *instance) *event {
	t.Helper()
	v := wait(t, s, "offer")
	execute(t, s, request{Op: "accept", ID: v.ID})
	return v
}
func TestRC2Outbox(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			_, a, b := extendedPair(t, false, auto)
			path := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			job := execute(t, a, controlRequest{Op: "outbox_enqueue", Path: path, Peer: "other", Due: time.Now().Unix() + 3600}).Data.(ts.Job)
			execute(t, a, controlRequest{Op: "outbox_pause", ID: job.ID})
			execute(t, a, controlRequest{Op: "outbox_retry", ID: job.ID})
			done := make(chan result, 1)
			if !auto {
				go func() { done <- a.call([]byte(`{"op":"outbox_next"}`)) }()
			}
			approveTransfer(t, b)
			rec := wait(t, b, "received")
			if data, err := os.ReadFile(rec.Path); err != nil || string(data) != "hello" {
				t.Fatal(err)
			}
			if !auto {
				if r := <-done; r.Code != "ok" {
					t.Fatal(r)
				}
			}
		})
	}
}
func TestRC2ShutdownPendingQueue(t *testing.T) {
	h, a, b := extendedPair(t, false, false)
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	execute(t, a, controlRequest{Op: "outbox_enqueue", Path: path, Peer: "other"})
	go a.call([]byte(`{"op":"outbox_next"}`))
	wait(t, b, "offer")
	done := make(chan int, 1)
	go func() { done <- shutdown(h) }()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("blocked on remote approval")
	}
}
func TestRC2Route(t *testing.T) {
	for _, quic := range []bool{false, true} {
		if quic && newDatagrams == nil {
			continue
		}
		_, a, b := extendedPair(t, quic, false)
		execute(t, a, request{Op: "send", Kind: "text", Peer: "other", Text: "hello"})
		approveTransfer(t, b)
		if wait(t, b, "received").Text != "hello" {
			t.Fatal("content")
		}
		wait(t, a, "sent")
		if !quic {
			off := false
			execute(t, a, controlRequest{Op: "route_update", Peer: "other", Name: "local", Available: &off, Metered: &off})
			if a.call([]byte(`{"op":"probe","peer":"other"}`)).Code == "ok" {
				t.Fatal("disabled route reused")
			}
		}
	}
}
func TestRC2Stream(t *testing.T) {
	_, a, b := extendedPair(t, false, false)
	data := bytes.Repeat([]byte("abcd"), 65537)
	path := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	execute(t, a, request{Op: "send_stream", Path: path, Peer: "other", MIME: "application/octet-stream"})
	offer := approveTransfer(t, b)
	var got []byte
	deadline := time.Now().Add(5 * time.Second)
	for len(got) < len(data) && time.Now().Before(deadline) {
		r := b.call(encode(t, controlRequest{Op: "stream_read", ID: offer.ID}))
		if r.Code == "pending" {
			time.Sleep(time.Millisecond)
			continue
		}
		if r.Code != "ok" {
			t.Fatal(r)
		}
		got = append(got, r.Data.([]byte)...)
	}
	if !bytes.Equal(data, got) {
		t.Fatal(len(got))
	}
	wait(t, b, "received")
	wait(t, a, "sent")
}
func TestRC2BatchAndWiFi(t *testing.T) {
	_, a, b := extendedPair(t, false, false)
	path := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(path, []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	execute(t, a, request{Op: "send_batch", Peer: "other", Selectable: true, Items: []item{{Path: path, Name: "one"}, {Path: path, Name: "two"}}})
	v := wait(t, b, "offer")
	execute(t, b, controlRequest{Op: "batch_items", ID: v.ID})
	execute(t, b, controlRequest{Op: "accept_selection", ID: v.ID, Indices: []int{1}})
	wait(t, b, "received")
	wait(t, a, "sent")
	execute(t, a, request{Op: "send_bundle", Peer: "other", Parts: []ts.Part{{Kind: "text", Value: "hello"}}})
	approveTransfer(t, b)
	wait(t, b, "received")
	wait(t, a, "sent")
	execute(t, a, request{Op: "send_wifi", Peer: "other", Text: `{"ssid":"fixture","security":"WPA2","password":"fixture-password"}`})
	wifi := approveTransfer(t, b)
	if wifi.WiFi != nil || bytes.Contains(encode(t, wifi), []byte("fixture-password")) {
		t.Fatal("secret before consent")
	}
	received := wait(t, b, "received")
	if received.WiFi == nil || received.WiFi.SSID != "fixture" {
		t.Fatal("missing wifi")
	}
}
func TestRC2PolicyAndPrivacy(t *testing.T) {
	c := config{Profile: filepath.Join(t.TempDir(), "profile"), Extensions: []string{"sdk.trim", "sdk.activity"}, Preset: "eco"}
	_, s := fixture(t, c)
	for _, op := range []string{"capabilities", "storage", "activity", "resources", "resource_trim", "network_status", "extension_list"} {
		execute(t, s, controlRequest{Op: op})
	}
	execute(t, s, controlRequest{Op: "resource_thermal", Name: "critical"})
	execute(t, s, controlRequest{Op: "resource_pressure", Name: "critical", Allow: true})
	if s.budget.Stats().Thermal != ts.ThermalCritical {
		t.Fatal("thermal")
	}
	for _, q := range []string{`{"op":"extension_call","name":"sdk.trim"}`, `{"op":"outbox_next"}`, `{"op":"drive_stop"}`, `{"op":"accept_selection","id":"hidden","indices":[0]}`, `{"op":"accept_basis","id":"hidden","path":"file"}`} {
		if s.call([]byte(q)).Code == "ok" {
			t.Fatal(q)
		}
	}
	execute(t, s, controlRequest{Op: "extension_call", Name: "sdk.activity"})
	execute(t, s, controlRequest{Op: "extension_call", Name: "sdk.trim", Allow: true})
	execute(t, s, controlRequest{Op: "extension_revoke"})
	if s.call([]byte(`{"op":"extension_call","name":"sdk.activity"}`)).Code == "ok" {
		t.Fatal("revocation")
	}
	for _, name := range []string{"tsnet.auth", "other-state"} {
		path := filepath.Join(s.dir, name)
		if err := os.WriteFile(path, []byte("private"), 0600); err != nil {
			t.Fatal(err)
		}
		if f, err := s.safeSource(path); err == nil {
			f.Close()
			t.Fatal("profile disclosure")
		}
	}
	c.Profile = filepath.Join(t.TempDir(), "other")
	c.ACL = `{"version":1,"default":"deny","default":"ask","devices":{}}`
	if _, code := open(encode(t, c)); code == ok {
		t.Fatal("ambiguous ACL")
	}
	c.ACL = ""
	c.Network = &networkConfig{Mode: "tsnet"}
	c.QUIC = true
	if _, code := open(encode(t, c)); code == ok {
		t.Fatal("mixed network")
	}
}

func TestRC2HostExtension(t *testing.T) {
	c := config{Profile: filepath.Join(t.TempDir(), "p"), HostExtensions: []hostExtension{
		{Name: "host.inspect", Kind: "provider", Permission: "view.read", Description: "Inspect local view"},
		{Name: "host.state", Kind: "event", Permission: "view.state", Description: "Local change"},
	}}
	_, s := fixture(t, c)
	call := controlRequest{Op: "extension_call", Name: "host.inspect"}
	if s.call(encode(t, call)).Code == "ok" {
		t.Fatal("missing approval")
	}
	call.Allow = true
	raw := encode(t, call)
	done := make(chan result, 1)
	for _, revoke := range []bool{false, true} {
		go func() { done <- s.call(raw) }()
		var pending result
		for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
			pending = s.call([]byte(`{"op":"extension_pending"}`))
			if pending.Code == "ok" {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if pending.ID == "" {
			t.Fatal("no host call")
		}
		if s.call([]byte(`{"op":"extension_pending"}`)).Code == "ok" {
			t.Fatal("host action claimed twice")
		}
		r := controlRequest{Op: "extension_reply", ID: pending.ID, Text: `{"ready":true}`, Allow: true}
		if revoke {
			execute(t, s, controlRequest{Op: "extension_revoke"})
		} else {
			execute(t, s, r)
		}
		got := <-done
		if (got.Code == "ok") == revoke {
			t.Fatal(got)
		}
		if s.call(encode(t, r)).Code == "ok" {
			t.Fatal("replay")
		}
		if !revoke {
			execute(t, s, controlRequest{Op: "extension_publish", Name: "host.state", Text: `{"state":"ready"}`})
			execute(t, s, controlRequest{Op: "extension_call", Name: "host.state"})
		}
	}
}

func TestRC2CrossProfile(t *testing.T) {
	dir := t.TempDir()
	_, s := fixture(t, config{Profile: filepath.Join(dir, "one")})
	key := filepath.Join(dir, "two", "tsnet.auth")
	h, _ := fixture(t, config{Profile: filepath.Dir(key)})
	if err := os.WriteFile(key, []byte("dummy"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if i == 1 {
			shutdown(h)
		}
		if f, err := s.safeSource(key); err == nil {
			f.Close()
			t.Fatal("other profile exposed")
		}
	}
	if _, rc := open(encode(t, map[string]any{"profile": filepath.Join(dir, "three"), "acl": ""})); rc != invalid {
		t.Fatal("empty explicit ACL")
	}
}
