package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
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
	h.Broadcast(uiMsg{"type": "ready", "self": "nSelf", "qr": "PRIVATE", "mcpSession": "PRIVATE"})
	h.Broadcast(uiMsg{"type": "mcp-confirm", "value": "PRIVATE", "id": "PRIVATE"})
	h.Broadcast(uiMsg{"type": "mcp", "enabled": true, "config": "PRIVATE"})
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
	for _, cmd := range []string{"mcp-enable", "mcp-decision", "mcp-status", "mcp-disable", "save", "file", "files", "folder", "decode-image", "clipboard-image", "pin", "unpin", "host-image", "handler", "open-link", "settings", "quit", "web", "inbox", "interfaces", "clipboard"} {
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

func TestWebDriveScopedResults(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprintf("hosted=%t", hosted), func(t *testing.T) {
			var cmd uiCommand
			w := &webSession{host: "127.0.0.1:1234", token: "test", hosted: hosted, submit: func(c uiCommand) bool { cmd = c; return true }}
			emit := func(m uiMsg) {
				if hosted {
					(&hostedWeb{session: w}).Broadcast(m)
					return
				}
				var e webEvent
				data, _ := json.Marshal(m)
				if err := json.Unmarshal(data, &e); err != nil {
					t.Fatal(err)
				}
				w.apply(e)
			}
			post := func(r webRequest, status int) string {
				t.Helper()
				b, _ := json.Marshal(r)
				res := webPost(w, string(b), nil)
				if res.Code != status || strings.Contains(res.Body.String(), "PRIVATE") {
					t.Fatal(res.Code, res.Body.String())
				}
				return res.Body.String()
			}
			fp, id := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
			emit(uiMsg{"type": "ready", "self": "self"})
			peers := func(online, trusted bool) {
				emit(uiMsg{"type": "peers", "peers": []webPeer{{ID: "peer", FP: fp, Trusted: trusted, Online: online}}})
			}
			list := webRequest{Cmd: "drive-list", ID: "peer", FP: fp, Confirm: true}
			peers(true, false)
			post(list, 400)
			peers(false, true)
			post(list, 400)
			peers(true, true)
			for _, r := range []webRequest{
				{Cmd: "drive-list", ID: "peer", FP: fp},
				{Cmd: "drive-list", ID: "peer", FP: id, Confirm: true},
				{Cmd: "drive-preview", ID: "peer", FP: fp, Value: id, Confirm: true},
				{Cmd: "drive-preview", Value: id, Confirm: true},
				{Cmd: "drive-get", ID: "peer", FP: fp, Value: id, Confirm: true},
				{Cmd: "drive-share", ID: "peer", FP: fp, Value: "/private", Confirm: true},
			} {
				post(r, 400)
			}
			submit := func(r webRequest) string {
				var request string
				if json.Unmarshal([]byte(post(r, 202)), &request) != nil || !requestID.MatchString(request) || request != cmd.Request || cmd.ID != r.ID || cmd.FP != r.FP || cmd.Cmd != r.Cmd || cmd.Value != r.Value || len(cmd.Paths) > 0 {
					t.Fatal(cmd)
				}
				return request
			}
			photo := strings.Repeat("11", 32)
			huge := strings.Repeat("22", 32)
			state := webRequest{Cmd: "state", ID: "peer", FP: fp, Request: submit(list)}
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "list", "items": []uiMsg{{"name": "PRIVATE", "id": id}}})
			post(state, 200)
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "list", "request": state.Request, "items": []uiMsg{{"name": "notes", "id": id, "path": "PRIVATE"}, {"name": "folder", "id": fp, "dir": true},
				{"name": "album/photo.JPEG", "id": photo, "size": 16 << 20},
				{"name": "huge.png", "id": huge, "size": (16 << 20) + 1}}})
			if !strings.Contains(post(state, 200), "notes") {
				t.Fatal("missing catalog")
			}
			preview := webRequest{Cmd: "drive-preview", ID: "peer", FP: fp, Request: state.Request, Value: fp, Confirm: true}
			post(preview, 400)
			preview.Value = strings.Repeat("de", 32)
			post(preview, 400)
			preview.Value = id
			state.Request = submit(preview)
			post(preview, 400)
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "preview", "request": preview.Request, "value": "PRIVATE"})
			emit(uiMsg{"type": "drive", "peer": "other", "action": "preview", "request": state.Request, "value": "PRIVATE"})
			post(state, 200)
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "preview", "request": state.Request, "value": "<script>notes</script>"})
			if result := post(state, 200); !strings.Contains(result, "notes") || strings.Contains(result, "<script>") {
				t.Fatal(result)
			}
			if strings.Contains(post(webRequest{Cmd: "state"}, 200), "notes") {
				t.Fatal("content leaked to general state")
			}
			thumbnail := webRequest{Cmd: "drive-thumbnail", ID: "peer", FP: fp, Request: state.Request, Value: photo}
			post(thumbnail, 400)
			thumbnail.Confirm = true
			for _, bad := range []string{id, huge, fp, "", strings.Repeat("00", 32)} {
				thumbnail.Value = bad
				post(thumbnail, 400)
			}
			thumbnail.Value = photo
			state.Request = submit(thumbnail)
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "thumbnail", "request": thumbnail.Request, "value": webTestPNG(t, 2, 2)})
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "thumbnail", "request": state.Request, "value": "PRIVATE"})
			if !strings.Contains(post(state, 200), "error") {
				t.Fatal("invalid PNG accepted")
			}
			thumbnail.Request = state.Request
			state.Request = submit(thumbnail)
			pngData := webTestPNG(t, 320, 320)
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "thumbnail", "request": state.Request, "value": pngData})
			if !strings.Contains(post(state, 200), pngData) || strings.Contains(post(webRequest{Cmd: "state"}, 200), pngData) {
				t.Fatal("thumbnail not scoped")
			}
			preview.Request = state.Request
			state.Request = submit(preview)
			emit(uiMsg{"type": "drive", "peer": "peer", "action": "error", "request": state.Request, "value": "PRIVATE"})
			if !strings.Contains(post(state, 200), "error") {
				t.Fatal("missing error")
			}
			peers(false, true)
			peers(true, true)
			preview.Request = state.Request
			post(preview, 400)
		})
	}
}

func webTestPNG(t *testing.T, width, height int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestWebThumbnailLimits(t *testing.T) {
	good := webTestPNG(t, 2, 3)
	raw, _ := base64.StdEncoding.DecodeString(good)
	for _, bad := range []string{"", good + "\n", strings.Repeat("A", 700000), webTestPNG(t, 321, 1), webTestPNG(t, 1, 321), base64.StdEncoding.EncodeToString(raw[:len(raw)-1]), base64.StdEncoding.EncodeToString(append(raw, 1))} {
		if validWebThumbnail(bad) {
			t.Fatal("invalid thumbnail accepted")
		}
	}
}
