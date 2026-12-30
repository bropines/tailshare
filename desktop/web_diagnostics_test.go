package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWebDiagnostics(t *testing.T) {
	var cmd uiCommand
	w := &webSession{host: "127.0.0.1:23456", token: "test", submit: func(c uiCommand) bool { cmd = c; return true }}
	h := &hostedWeb{session: w}
	post := func(r webRequest, status int) string {
		t.Helper()
		b, _ := json.Marshal(r)
		res := webPost(w, string(b), nil)
		if res.Code != status || strings.Contains(res.Body.String(), "PRIVATE") {
			t.Fatal(res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	pin := strings.Repeat("cd", 32)
	probe := webRequest{Cmd: "web-probe", Confirm: true, ID: "peer", FP: pin, Value: "tcp"}
	status := webRequest{Cmd: "web-status", Confirm: true}
	post(status, 400)
	h.Broadcast(uiMsg{"type": "ready", "self": "self"})
	post(probe, 400)
	peers := func(online, trusted bool) {
		h.Broadcast(uiMsg{"type": "peers", "peers": []webPeer{{ID: "peer", FP: pin, Online: online, Trusted: trusted}}})
	}
	peers(false, true)
	post(probe, 400)
	peers(true, false)
	post(probe, 400)
	peers(true, true)
	for _, cmd := range []string{"tool", "tool-cancel", "sync-push", "clip-list", "outbox-list", "rules-run", "web-status"} {
		post(webRequest{Cmd: cmd, Value: "/private", Confirm: true}, 400)
	}
	if webPost(w, `{"cmd":"web-probe","options":{"file":"/private"}}`, nil).Code != 400 {
		t.Fatal("unexpected options")
	}
	invalid := probe
	invalid.Confirm = false
	post(invalid, 400)
	invalid = probe
	invalid.Value = "--file"
	post(invalid, 400)
	invalid = probe
	invalid.FP = strings.Repeat("12", 32)
	post(invalid, 400)
	submit := func(r webRequest) webRequest {
		t.Helper()
		var id string
		if json.Unmarshal([]byte(post(r, 202)), &id) != nil || id != cmd.Request || !requestID.MatchString(id) || !cmd.Accepted || cmd.Cmd != r.Cmd || cmd.Value != r.Value || cmd.ID != r.ID || cmd.FP != r.FP {
			t.Fatal(cmd)
		}
		return webRequest{Cmd: "state", Diagnostic: id}
	}
	state := submit(status)
	post(probe, 400)
	h.Broadcast(uiMsg{"type": "tool", "request": cmd.Request, "value": "PRIVATE", "action": "output"})
	h.Broadcast(uiMsg{"type": "web-result", "request": "old", "action": "web-status", "summary": webSummary{Jobs: 666}})
	if strings.Contains(post(state, 200), "666") {
		t.Fatal("stale result")
	}
	dir := t.TempDir()
	write := func(name, value string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".outbox-snapshot", "PRIVATE")
	write("outbox.json", `{"profile":"test","groups":{"PRIVATE":[{"id":"PRIVATE"}]},"items":[{"path":"PRIVATE"},{"id":"PRIVATE"}]}`)
	s := &guiSession{ctx: t.Context(), dir: dir, network: network{profile: "test"}, prefs: settings{Prehash: true, AutoNetwork: "PRIVATE", Apps: map[string]string{"app": "PRIVATE"}}}
	var workers sync.WaitGroup
	events := make(chan uiMsg, 1)
	if err := startWebDiagnostic(s, cmd, &workers, events); err != nil {
		t.Fatal(err)
	}
	workers.Wait()
	m := <-events
	if b, _ := json.Marshal(m); strings.Contains(string(b), "PRIVATE") {
		t.Fatal("leaked private data")
	}
	h.Broadcast(m)
	if body := post(state, 200); !strings.Contains(body, `"Jobs":2`) || !strings.Contains(body, `"Groups":1`) || !strings.Contains(body, `"Prehash":true`) {
		t.Fatal(body)
	}
	if strings.Contains(post(webRequest{Cmd: "state"}, 200), "Jobs") {
		t.Fatal("diagnostics leaked to general state")
	}
	if _, err := os.Stat(filepath.Join(dir, ".outbox-snapshot")); err != nil {
		t.Fatal("summary modified outbox")
	}
	var other webSummary
	webQueueSummary(dir, "other", &other)
	if other.QueueKnown {
		t.Fatal("wrong profile")
	}
	state = submit(probe)
	h.Broadcast(uiMsg{"type": "web-result", "request": cmd.Request, "action": "web-probe", "peer": "peer", "value": "PRIVATE", "summary": webSummary{Jobs: 666}})
	if body := post(state, 200); !strings.Contains(body, `"OK":true`) || strings.Contains(body, "666") {
		t.Fatal(body)
	}
	peers(false, true)
	if strings.Contains(post(state, 200), `"OK":true`) {
		t.Fatal("revoked probe")
	}
	peers(true, true)
	probe.Value = "quic"
	if quicAvailable {
		submit(probe)
	} else {
		post(probe, 400)
	}
}
