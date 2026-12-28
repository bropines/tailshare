package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func webPost(w *webSession, data string, alter func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api", strings.NewReader(data))
	r.Host = w.host
	r.Header.Set("Authorization", "Bearer "+w.token)
	r.Header.Set("Origin", "http://"+w.host)
	r.Header.Set("Content-Type", "application/json")
	if alter != nil {
		alter(r)
	}
	out := httptest.NewRecorder()
	w.ServeHTTP(out, r)
	return out
}

func TestWebBoundary(t *testing.T) {
	w := &webSession{host: "127.0.0.1:23456", token: "example-secret"}
	const state = `{"cmd":"state"}`
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Host = "attacker.invalid" },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("Origin", "https://example.test") },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") },
		func(r *http.Request) { r.Method = "OPTIONS" },
		func(r *http.Request) { r.URL.RawQuery = "token=example-secret" },
	} {
		got := webPost(w, state, change)
		if got.Code != 403 || got.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal(got.Code)
		}
	}
	for _, path := range []string{"/", "/app.js", "/style.css", "/api", "/../main.go", "/webui/index.html"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Host = w.host
		rec := httptest.NewRecorder()
		w.ServeHTTP(rec, req)
		valid := path == "/" || path == "/app.js" || path == "/style.css"
		if (rec.Code == 200) != valid || strings.Contains(rec.Body.String(), w.token) || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(path)
		}
	}
	if webPost(w, state, nil).Code != 200 {
		t.Fatal("state unavailable")
	}
}

func TestHostedWeb(t *testing.T) {
	sent := make(chan uiCommand, 4)
	h, err := startHostedWeb(t.Context(), func(c uiCommand) bool { sent <- c; return true })
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	u, err := url.Parse(h.URL())
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.RawQuery != "" || len(u.Fragment) != 43 {
		t.Fatal("invalid listen URL")
	}
	if webPost(h.session, `{"cmd":"connect"}`, nil).Code != 400 {
		t.Fatal("hosted reconnect allowed")
	}
	fp := strings.Repeat("cd", 32)
	h.Broadcast(uiMsg{"type": "ready", "self": "nSelf", "qr": "PRIVATE"})
	h.Broadcast(uiMsg{"type": "peers", "peers": []uiMsg{{"id": "nPeer", "trusted": true, "fp": fp}, {"id": "PRIVATE", "trusted": false, "fp": fp}}})
	h.Broadcast(uiMsg{"type": "offer", "id": "pending", "kind": "text", "peer": "nPeer", "value": "PRIVATE"})
	h.Broadcast(uiMsg{"type": "offer", "id": "file", "kind": "file", "name": "PRIVATE"})
	h.Broadcast(uiMsg{"type": "error", "message": "PRIVATE"})
	h.Broadcast(uiMsg{"type": "received", "kind": "wifi", "value": "PRIVATE"})
	check := func(body string, status int) {
		t.Helper()
		got := webPost(h.session, body, nil)
		if got.Code != status || strings.Contains(got.Body.String(), "PRIVATE") {
			t.Fatal("bad response", got.Code)
		}
	}
	check(`{"cmd":"state"}`, 200)
	for _, cmd := range []string{"save", "file", "files", "folder", "decode-image", "clipboard-image", "pin", "unpin", "host-image", "handler", "open-link", "settings", "quit", "web", "inbox", "interfaces", "clipboard"} {
		check(fmt.Sprintf(`{"cmd":%q,"value":"test"}`, cmd), 400)
	}
	for _, bad := range []string{`{"cmd":"accept","id":"file"}`, `{"cmd":"accept","id":"missing"}`, `{"cmd":"peers","paths":["private"]}`, `{"cmd":"connect","ip":"127.0.0.1"}`, `{"cmd":"state"}{}`, strings.Repeat(" ", 401<<10) + `{"cmd":"state"}`} {
		check(bad, 400)
	}
	body := func(cmd, id, pin, value string, confirm bool) string {
		b, _ := json.Marshal(webRequest{Cmd: cmd, ID: id, FP: pin, Value: value, Confirm: confirm})
		return string(b)
	}
	check(body("text", "nPeer", fp, "test", false), 400)
	check(body("text", "nPeer", "stale", "test", true), 400)
	check(body("text", "PRIVATE", fp, "test", true), 400)
	check(body("send", "nPeer", fp, "file:///private", true), 400)
	if len(sent) != 0 {
		t.Fatal("submitted forbidden command")
	}
	check(body("send", "nPeer", fp, "https://example.test", true), 202)
	if c := <-sent; c.Cmd != "send" || c.FP != fp || c.ID != "nPeer" || c.Value != "https://example.test" || len(c.Paths) != 0 {
		t.Fatal(c)
	}
	check(`{"cmd":"accept","id":"pending"}`, 202)
	if c := <-sent; c.Cmd != "accept" || c.ID != "pending" {
		t.Fatal(c)
	}
	h.Broadcast(uiMsg{"type": "received", "kind": "text", "peer": "nPeer", "id": "pending", "value": "<script>alert(1)</script>"})
	check(`{"cmd":"accept","id":"pending"}`, 400)
	got := webPost(h.session, `{"cmd":"state"}`, nil).Body.String()
	if strings.Contains(got, "<script>") || !strings.Contains(got, "alert(1)") {
		t.Fatal("message missing or not escaped")
	}
	h.Broadcast(uiMsg{"type": "ready", "self": "lan:192.168.10.1"})
	h.Broadcast(uiMsg{"type": "offer", "id": "lanRequest", "peer": "lan:192.168.10.2", "kind": "link"})
	check(`{"cmd":"accept","id":"lanRequest"}`, 400)
	h.Broadcast(uiMsg{"type": "disconnected"})
	check(body("text", "nPeer", fp, "test", true), 400)
	if strings.Contains(webPost(h.session, `{"cmd":"state"}`, nil).Body.String(), "alert(1)") {
		t.Fatal("profile data retained")
	}
}

func TestWebStandaloneLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	done := make(chan error, 1)
	go func() { done <- runWeb(ctx, w); w.Close() }()
	var address string
	if _, err := fmt.Fscanln(r, &address); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatal("invalid local URL")
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://"+u.Host+"/api", strings.NewReader(`{"cmd":"state"}`))
	req.Header.Set("Origin", "http://"+u.Host)
	req.Header.Set("Authorization", "Bearer "+u.Fragment)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown hung")
	}
}
