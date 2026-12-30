package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/bropines/tailshare"
	"tailscale.com/client/local"
)

//go:embed webui/index.html webui/app.js webui/style.css
var webAssets embed.FS

type hostedWeb struct {
	session *webSession
	server  *http.Server
	stopped chan struct{}
	stop    func() bool
}

func startHostedWeb(ctx context.Context, submit func(uiCommand) bool) (*hostedWeb, error) {
	return startWeb(ctx, submit, true)
}

func startWeb(ctx context.Context, submit func(uiCommand) bool, hosted bool) (*hostedWeb, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	w := &webSession{host: l.Addr().String(), token: base64.RawURLEncoding.EncodeToString(key[:]), submit: submit, hosted: hosted}
	server := &http.Server{Handler: w, ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}

	h := &hostedWeb{session: w, server: server, stopped: make(chan struct{})}
	h.stop = context.AfterFunc(ctx, func() { server.Close() })
	go func() { defer close(h.stopped); _ = server.Serve(l) }()
	return h, nil
}

func (h *hostedWeb) URL() string { return "http://" + h.session.host + "/#" + h.session.token }
func (h *hostedWeb) Close() {
	h.stop()
	h.server.Close()
	<-h.stopped
	h.session.mu.Lock()
	h.session.submit = nil
	h.session.state = webState{}
	h.session.mu.Unlock()
}

func (h *hostedWeb) Broadcast(m uiMsg) {
	// Decode the same restricted event schema as the stdio frontend. Never
	// expose native previews, local paths, private settings or arbitrary error text.
	switch m["type"] {
	case "web-result", "drive", "ready", "disconnected", "offer", "progress", "cancelled", "failed", "expired", "received", "peers", "status", "error":
	default:
		return
	}
	var e webEvent
	if b, err := json.Marshal(m); err == nil && json.Unmarshal(b, &e) == nil {
		h.session.apply(e)
	}
}

// runWeb exposes a restricted frontend to one in-process stdio session.
func runWeb(ctx context.Context, out io.Writer) error {
	pending := make(chan uiCommand, 16)
	h, err := startWeb(ctx, func(c uiCommand) bool {
		select {
		case pending <- c:
			return true
		default:
			return false
		}
	}, false)
	if err != nil {
		return err
	}
	defer h.Close()
	if _, err = fmt.Fprintln(out, h.URL()); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inputs, commands := io.Pipe()
	events, outputs := io.Pipe()
	backend := make(chan error, 1)
	go func() {
		err := runUI(ctx, &local.Client{}, inputs, outputs)
		outputs.Close()
		backend <- err
	}()
	go func() {
		enc := json.NewEncoder(commands)
		for {
			select {
			case c := <-pending:
				if enc.Encode(c) != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer events.Close()
		d := json.NewDecoder(events)
		for {
			var e webEvent
			if d.Decode(&e) != nil {
				cancel()
				return
			}
			h.session.apply(e)
		}
	}()

	select {
	case <-h.stopped:
	case <-ctx.Done():
	}
	cancel()
	// Keep the event reader alive until runUI has written its final status
	// and closed outputs. Closing it here races startup enumeration on Windows.
	commands.Close()
	defer inputs.Close()
	if e := <-backend; e != nil && !errors.Is(e, context.Canceled) {
		return e
	}

	return nil
}

type webPeer struct {
	ID, Name, FP    string
	Trusted, Online bool
}
type webDrive struct {
	peer, fp, request, pending string
	Action                     string
	Items                      []tailshare.DriveEntry `json:",omitempty"`
	Value                      string                 `json:",omitempty"`
}
type webEvent struct {
	Summary                                    *webSummary
	Action, Request                            string
	Items                                      []tailshare.DriveEntry
	Type, ID, Peer, Kind, Value, Self, Message string
	Total                                      int64
	Outgoing                                   bool
	Peers                                      []webPeer
}
type webItem struct {
	ID, Peer, Kind, Value string
	Total                 int64
}
type webState struct {
	diagnostic       *webDiagnostic
	drive            *webDrive
	Hosted           bool
	Self, Status     string
	Peers            []webPeer
	Offers, Received []webItem
}
type webSession struct {
	host, token string
	submit      func(uiCommand) bool
	hosted      bool
	mu          sync.Mutex
	state       webState
}

// Only accept a bounded PNG produced by the thumbnail worker. Never pass
// arbitrary source file bytes or a remote URL to the browser.
func validWebThumbnail(value string) bool {
	const limit = 512 << 10
	if len(value) > base64.StdEncoding.EncodedLen(limit) {
		return false
	}
	data, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(data) > limit || len(value) != base64.StdEncoding.EncodedLen(len(data)) {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 320 || cfg.Height > 320 {
		return false
	}
	reader := bytes.NewReader(data)
	_, err = png.Decode(reader)
	return err == nil && reader.Len() == 0
}

func webThumbnailSource(item tailshare.DriveEntry) bool {
	if item.Size <= 0 || item.Size > 16<<20 {
		return false
	}
	switch strings.ToLower(path.Ext(item.Name)) {
	case ".jpg", ".jpeg", ".png":
		return true
	}
	return false
}

func (w *webSession) apply(e webEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := &w.state
	if strings.HasPrefix(e.Self, "lan:") {
		*s = webState{Status: "unsupported"}
		return
	}
	if e.Type != "ready" && e.Type != "disconnected" && e.Type != "error" && (s.Self == "" || strings.HasPrefix(e.Peer, "lan:")) {
		return
	}
	switch e.Type {
	case "ready":
		*s = webState{Self: e.Self, Status: "connected"}
	case "disconnected":
		*s = webState{Status: "disconnected"}
	case "peers":
		s.Peers = nil
		for _, p := range e.Peers {
			if p.Trusted && validPin(p.FP) && p.ID != "" && !strings.HasPrefix(p.ID, "lan:") {
				s.Peers = append(s.Peers, p)
			}
		}
		if d := s.drive; d != nil && !s.drivePeer(d.peer, d.fp) {
			s.drive = nil
		}
		if !s.diagnostic.valid(s) {
			s.diagnostic = nil
		}
	case "web-result":
		s.finishDiagnostic(e)
	case "drive":
		d := s.drive
		if d == nil || d.pending == "" || d.peer != e.Peer || d.request != e.Request || !s.drivePeer(d.peer, d.fp) {
			return
		}
		switch {
		case e.Action == "error" || e.Action == "cancel":
			d.Action = "error" // Backend errors may include local paths.
		case e.Action == "list" && d.pending == "list":
			d.Action, d.Items = "list", e.Items
		case e.Action == "preview" && d.pending == "preview" && len(e.Value) <= 65536:
			d.Action, d.Value = "preview", e.Value
		case e.Action == "thumbnail" && d.pending == "thumbnail":
			if validWebThumbnail(e.Value) {
				d.Action, d.Value = "thumbnail", e.Value
			} else {
				d.Action = "error"
			}
		default:
			return
		}
		d.pending = ""
	case "error":
		s.finishDiagnostic(e)
		s.Status = "failed"
	case "status":
		switch e.Message {
		case "Доставлено":
			s.Status = "delivered"
		case "Отправка…":
			s.Status = "sending"
		}
	case "offer":
		if len(s.Offers) < 128 {
			s.Offers = append(s.Offers, webItem{ID: e.ID, Peer: e.Peer, Kind: e.Kind, Total: e.Total})
		}
	case "received", "cancelled", "failed", "expired", "progress":
		if e.Outgoing {
			return
		}
		for i, item := range s.Offers {
			if item.ID == e.ID {
				s.Offers = append(s.Offers[:i], s.Offers[i+1:]...)
				break
			}
		}
		if e.Type == "received" && (e.Kind == "link" || e.Kind == "text") {
			s.Received = append([]webItem{{ID: e.ID, Peer: e.Peer, Kind: e.Kind, Value: e.Value, Total: e.Total}}, s.Received...)
			if len(s.Received) > 16 {
				s.Received = s.Received[:16]
			}
		}
	}
}

// No uiCommand is ever decoded from HTTP. Even a valid bearer can only submit
// these fields and must reference a live offer or an existing pinned peer.
type webRequest struct {
	Diagnostic                  string
	Cmd, ID, FP, Value, Request string
	Confirm                     bool
}

func (s *webState) drivePeer(id, fp string) bool {
	for _, p := range s.Peers {
		if p.ID == id && p.FP == fp && p.Trusted && p.Online && s.Self != "" {
			return true
		}
	}
	return false
}

func (d *webDrive) matches(r webRequest) bool {
	return d != nil && d.peer == r.ID && d.fp == r.FP && d.request == r.Request
}

func webRequestID() string {
	var b [16]byte
	rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (w *webSession) allow(r webRequest) (uiCommand, bool) {
	s := &w.state
	switch r.Cmd {
	case "web-probe", "web-status":
		if !r.Confirm || s.Self == "" || r.Request != "" || r.Diagnostic != "" || s.diagnostic.valid(s) && !s.diagnostic.Done {
			break
		}
		if r.Cmd == "web-status" {
			if r.ID != "" || r.FP != "" || r.Value != "" {
				break
			}
		} else if !s.drivePeer(r.ID, r.FP) || !(r.Value == "tcp" || r.Value == "quic" && quicAvailable) {
			break
		}
		return uiCommand{Cmd: r.Cmd, ID: r.ID, FP: r.FP, Value: r.Value, Accepted: true, Request: webRequestID()}, true
	case "drive-list", "drive-preview", "drive-thumbnail":
		if !r.Confirm || !s.drivePeer(r.ID, r.FP) {
			break
		}
		if r.Cmd == "drive-list" {
			if r.Value != "" || r.Request != "" {
				break
			}
		} else {
			d := s.drive
			if !d.matches(r) || d.pending != "" || !validPin(r.Value) {
				break
			}
			found := false
			for _, item := range d.Items {
				if !item.Dir && item.ID == r.Value && (r.Cmd != "drive-thumbnail" || webThumbnailSource(item)) {
					found = true
					break
				}
			}
			if !found {
				break
			}
		}
		return uiCommand{Cmd: r.Cmd, ID: r.ID, FP: r.FP, Value: r.Value, Request: webRequestID()}, true
	case "connect":
		return uiCommand{Cmd: "connect"}, !w.hosted && s.Self == "" && r.ID == "" && r.Value == "" && r.FP == ""
	case "peers":
		return uiCommand{Cmd: "peers"}, s.Self != "" && r.ID == "" && r.Value == "" && r.FP == ""
	case "accept", "reject":
		for _, item := range s.Offers {
			if item.ID == r.ID && (r.Cmd == "reject" || item.Kind == "text" || item.Kind == "link") {
				return uiCommand{Cmd: r.Cmd, ID: r.ID}, r.Value == "" && r.FP == ""
			}
		}
	case "send", "text":
		if !r.Confirm || validateText(r.Value) != nil {
			return uiCommand{}, false
		}
		if r.Cmd == "send" {
			u, err := url.Parse(r.Value)
			if err != nil || len(r.Value) > 16<<10 || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
				return uiCommand{}, false
			}
		}
		for _, p := range s.Peers {
			if r.ID == p.ID && r.FP == p.FP {
				return uiCommand{Cmd: r.Cmd, ID: p.ID, FP: p.FP, Value: r.Value}, true
			}
		}
	}
	return uiCommand{}, false
}

func (w *webSession) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	h := out.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; object-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	if r.Host != w.host || r.URL.RawQuery != "" || r.URL.IsAbs() {
		out.WriteHeader(403)
		return
	}
	if r.Method == "GET" {
		var asset, mime string
		switch r.URL.Path {
		case "/":
			asset, mime = "index.html", "text/html"
		case "/app.js":
			asset, mime = "app.js", "text/javascript"
		case "/style.css":
			asset, mime = "style.css", "text/css"
		default:
			out.WriteHeader(404)
			return
		}
		b, _ := webAssets.ReadFile("webui/" + asset)
		h.Set("Content-Type", mime+"; charset=utf-8")
		out.Write(b)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/api" || r.Header.Get("Origin") != "http://"+w.host || r.Header.Get("Content-Type") != "application/json" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+w.token)) != 1 {
		out.WriteHeader(403)
		return
	}
	d := json.NewDecoder(http.MaxBytesReader(out, r.Body, 400<<10))
	d.DisallowUnknownFields()
	var req webRequest
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
		out.WriteHeader(400)
		return
	}
	w.mu.Lock()
	if req.Cmd == "state" {
		w.state.Hosted = w.hosted
		// Only the tab polling its explicit request sees Drive content.
		response := struct {
			webState
			Diagnostic    *webDiagnostic `json:",omitempty"`
			QUICAvailable bool
			Drive         *webDrive `json:",omitempty"`
		}{webState: w.state, QUICAvailable: quicAvailable}
		if req.Diagnostic != "" {
			if d := w.state.diagnostic; d.valid(&w.state) && d.request == req.Diagnostic {
				response.Diagnostic = d
			} else {
				response.Diagnostic = &webDiagnostic{Done: true}
			}
		}
		if req.Request != "" {
			d := w.state.drive
			if d.matches(req) && w.state.drivePeer(req.ID, req.FP) {
				response.Drive = &webDrive{Action: d.Action, Value: d.Value}
				if d.Action == "list" {
					response.Drive.Items = d.Items
				}
			} else {
				response.Drive = &webDrive{Action: "error"}
			}
		}
		data, err := json.Marshal(response)
		w.mu.Unlock()
		if err != nil {
			out.WriteHeader(500)
			return
		}
		h.Set("Content-Type", "application/json")
		out.Write(data)
		return
	}
	c, ok := w.allow(req)
	if !ok {
		w.mu.Unlock()
		out.WriteHeader(400)
		return
	}
	status := http.StatusAccepted
	if w.submit != nil && w.submit(c) {
		if c.Cmd == "web-status" || c.Cmd == "web-probe" {
			w.state.diagnostic = &webDiagnostic{request: c.Request, cmd: c.Cmd, peer: c.ID, fp: c.FP, expires: time.Now().Add(20 * time.Second)}
		} else if c.Request != "" {
			d := &webDrive{peer: c.ID, fp: c.FP, request: c.Request, pending: strings.TrimPrefix(c.Cmd, "drive-")}
			if c.Cmd == "drive-preview" || c.Cmd == "drive-thumbnail" {
				d.Items = w.state.drive.Items
			}
			w.state.drive = d
		} else {
			w.state.Status = "sent"
		}
	} else {
		status = http.StatusTooManyRequests
	}
	w.mu.Unlock()
	if status == http.StatusAccepted && c.Request != "" {
		h.Set("Content-Type", "application/json")
		out.WriteHeader(status)
		json.NewEncoder(out).Encode(c.Request)
		return
	}
	out.WriteHeader(status)
}
