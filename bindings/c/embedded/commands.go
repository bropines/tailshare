package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
)

type item struct {
	Path string `json:"path"`
	Name string `json:"name"`
	MIME string `json:"mime,omitempty"`
	Dir  bool   `json:"dir,omitempty"`
}
type request struct {
	Items      []item    `json:"items,omitempty"`
	Parts      []ts.Part `json:"parts,omitempty"`
	Selectable bool      `json:"selectable,omitempty"`
	Version    string    `json:"version,omitempty"`

	Op      string `json:"op"`
	ID      string `json:"id"`
	Peer    string `json:"peer"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Name    string `json:"name"`
	MIME    string `json:"mime"`
	Text    string `json:"text"`
	Timeout int    `json:"timeout_ms"`
}

type result struct {
	Data    any    `json:"data,omitempty"`
	Code    string `json:"code"`
	ID      string `json:"id,omitempty"`
	Pin     string `json:"pin,omitempty"`
	Address string `json:"address,omitempty"`
	Event   *event `json:"event,omitempty"`
}

type event struct {
	Operation string   `json:"operation,omitempty"`
	Selected  []string `json:"selected,omitempty"`

	Diagnostics *ts.TransferDiagnostics `json:"diagnostics,omitempty"`
	ETA         int64                   `json:"eta_seconds,omitempty"`
	Payload     int64                   `json:"payload_bytes,omitempty"`
	Block       int64                   `json:"block_bytes,omitempty"`

	WiFi    *ts.WiFi `json:"wifi,omitempty"`
	Count   int      `json:"count,omitempty"`
	Reused  int64    `json:"reused,omitempty"`
	Window  int      `json:"window,omitempty"`
	Retries int      `json:"retries,omitempty"`

	Type     string `json:"type"`
	ID       string `json:"id"`
	Peer     string `json:"peer"`
	Kind     string `json:"kind"`
	Outgoing bool   `json:"outgoing"`
	Name     string `json:"name,omitempty"`
	MIME     string `json:"mime,omitempty"`
	Path     string `json:"path,omitempty"`
	Text     string `json:"text,omitempty"`
	Total    int64  `json:"total"`
	Done     int64  `json:"done"`
	Rate     int64  `json:"bytes_per_second,omitempty"`
	Code     string `json:"code,omitempty"`
}

type job struct {
	cancel, discard context.CancelFunc
	operation       string
}

// Allocate one terminal event slot per announced offer and active send.
// The bounded queue cannot block an engine callback. New offers which can't
// be announced are left to expire. No implicit consent or lost result.
func (s *instance) free() int {
	return cap(s.events) - len(s.events) - len(s.outgoing) - len(s.incoming)
}
func (s *instance) notify(v ts.Event) {
	ev := event{Diagnostics: v.Diagnostics, ETA: v.ETASeconds, Payload: v.PayloadBytes, Block: v.BlockBytes, Count: v.Count, Reused: v.ReusedBytes, Window: v.Window, Retries: v.Retries, Type: v.Type, ID: v.ID, Peer: v.PeerID, Kind: v.Kind, Outgoing: v.Outgoing, Name: v.Name, MIME: v.MIME, Path: v.Path, Text: v.Text, Total: v.Total, Done: v.Done, Rate: v.BytesPerSecond}
	if v.Type == "received" {
		ev.WiFi = v.WiFi
	}
	if v.URL != "" {
		ev.Text = v.URL
	}
	if ev.Kind == "link" || ev.Kind == "text" {
		ev.Total = int64(v.Size)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	if v.Outgoing {
		ev.ID = v.Tag
		j, ok := s.outgoing[ev.ID]
		if ok && len(v.ID) == 32 && v.Kind != "stream" {
			j.operation = v.ID
			ev.Operation = v.ID
			s.outgoing[ev.ID] = j
		}
		if !ok || s.free() <= 16 {
			return
		}
	} else if v.Type == "offer" {
		if s.free() < 2 {
			s.overflow = true
			return
		}
		s.incoming[v.ID] = true
	} else if !s.incoming[v.ID] {
		return
	} else if v.Type == "progress" || v.Type == "accepted" {
		if s.free() <= 16 {
			return
		}
	} else {
		delete(s.incoming, v.ID)
		s.releaseBasis(v.ID)
	}
	s.events <- ev
}

func (s *instance) call(data []byte) result {
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return result{Code: "closed"}
	}
	s.calls.Add(1)
	s.mu.Unlock()
	defer s.calls.Done()
	var header struct {
		Op string `json:"op"`
	}
	if len(data) > requestLimit || json.Unmarshal(data, &header) != nil {
		return result{Code: "invalid"}
	}
	switch header.Op {
	case "status", "poll", "send", "accept", "reject", "cancel", "discard", "send_bundle", "send_batch", "send_wifi", "send_snapshot", "send_stream", "send_prehashed":
	default:
		slots := s.slots
		switch header.Op {
		case "extension_pending", "extension_reply", "extension_revoke", "drive_prompt", "drive_decide", "drive_stop", "drive_revoke", "stream_read", "route_update":
			slots = s.urgent
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return result{Code: "busy"}
		}
		if header.Op == "network_login" {
			return s.networkLogin(data)
		}
		if strings.HasPrefix(header.Op, "drive_") || strings.HasPrefix(header.Op, "sync_") {
			return s.driveCall(header.Op, data)
		}
		return s.control(data)
	}
	var r request
	if !decode(data, &r) || r.Op != header.Op {
		return result{Code: "invalid"}
	}
	if s.ctx.Err() != nil {
		return result{Code: "closed"}
	}
	var err error
	switch r.Op {
	case "status":
		return result{Code: "ok", Pin: s.pin, Address: s.address}
	case "poll":
		if r.Timeout < 0 || r.Timeout > 60000 {
			return result{Code: "invalid"}
		}
		s.mu.Lock()
		overflow := s.overflow
		s.overflow = false
		s.mu.Unlock()
		if overflow {
			return result{Code: "overflow"}
		}
		select {
		case v := <-s.events:
			return result{Code: "ok", Event: &v}
		default:
		}
		if r.Timeout == 0 {
			return result{Code: "timeout"}
		}
		timer := time.NewTimer(time.Duration(r.Timeout) * time.Millisecond)
		defer timer.Stop()
		select {
		case v := <-s.events:
			return result{Code: "ok", Event: &v}
		case <-s.ctx.Done():
			return result{Code: "closed"}
		case <-timer.C:
			return result{Code: "timeout"}
		}
	case "send", "send_batch", "send_bundle", "send_wifi", "send_snapshot", "send_stream", "send_prehashed":
		if r.Op != "send" {
			r.Kind = strings.TrimPrefix(r.Op, "send_")
		} else if r.Kind != "file" && r.Kind != "text" && r.Kind != "link" {
			return result{Code: "invalid"}
		}
		return s.send(r)
	case "accept", "reject", "cancel", "discard":
		s.mu.Lock()
		j, out := s.outgoing[r.ID]
		in := s.incoming[r.ID]
		s.mu.Unlock()
		switch {
		case out && r.Op == "cancel":
			j.cancel()
		case out && r.Op == "discard":
			j.discard()
		case !in:
			err = ts.ErrOffer
		case r.Op == "accept":
			err = s.engine.Accept(r.ID)
		case r.Op == "reject":
			err = s.engine.Reject(r.ID)
		case r.Op == "discard":
			err = s.engine.CancelAndDiscard(r.ID)
		default:
			err = s.engine.Cancel(r.ID)
		}
	default:
		return result{Code: "invalid"}
	}
	return result{Code: ts.ErrorCode(err)}
}

func (s *instance) send(r request) result {
	if s.peers[r.Peer].Port() == 0 {
		return result{Code: "untrusted"}
	}
	switch r.Kind {
	case "batch", "bundle":
		if len(r.Items) > 4096 || r.Kind == "batch" && len(r.Items) == 0 || r.Kind == "bundle" && ts.ValidateParts(r.Parts) != nil {
			return result{Code: "invalid"}
		}
	case "wifi":
		if _, err := ts.ParseWiFi([]byte(r.Text)); err != nil {
			return result{Code: "invalid"}
		}
	case "file", "stream", "prehashed", "snapshot":
		if !filepath.IsAbs(r.Path) || strings.ContainsRune(r.Path, 0) || r.Text != "" {
			return result{Code: "invalid"}
		}
		if r.Name == "" {
			r.Name = filepath.Base(r.Path)
		}
	case "link", "text":
		if r.Text == "" || r.Path != "" || r.Name != "" || r.MIME != "" {
			return result{Code: "invalid"}
		}
	default:
		return result{Code: "invalid"}
	}
	var entropy [16]byte
	rand.Read(entropy[:])
	id := "tx-" + hex.EncodeToString(entropy[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return result{Code: "closed"}
	}
	if len(s.outgoing) >= 32 || s.free() < 1 {
		return result{Code: "busy"}
	}
	parent, cancel := context.WithCancel(s.ctx)
	ctx, discard := ts.WithDiscardOnCancel(ts.WithTag(parent, id))
	s.outgoing[id] = job{cancel: cancel, discard: discard}
	s.workers.Go(func() {
		defer cancel()
		var err error
		var selected []string
		switch r.Kind {
		case "file", "stream", "prehashed", "snapshot":
			err = s.sendFile(ctx, r)
		case "batch", "bundle":
			err = s.sendItems(ctx, r, &selected)
		case "wifi":
			w, _ := ts.ParseWiFi([]byte(r.Text))
			err = s.engine.SendWiFi(ctx, r.Peer, w)
		case "link":
			err = s.engine.SendLink(ctx, r.Peer, r.Text)
		case "text":
			err = s.engine.SendText(ctx, r.Peer, r.Text)
		}
		v := event{Type: "sent", Code: ts.ErrorCode(err), ID: id, Outgoing: true, Peer: r.Peer, Kind: r.Kind}
		if err != nil {
			v.Type = "failed"
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				v.Type = "cancelled"
				v.Code = "cancelled"
			}
		}
		s.mu.Lock()
		v.Operation = s.outgoing[id].operation
		v.Selected = selected
		delete(s.outgoing, id)
		s.events <- v
		s.mu.Unlock()
	})
	return result{Code: "ok", ID: id}
}

// Hold the checked descriptor through transfer. Never stage our signing
// identity, including via a hard link or a path swap.
func (s *instance) sendFile(ctx context.Context, r request) error {
	f, err := s.safeSource(r.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	switch r.Kind {
	case "prehashed":
		return s.engine.SendOpenFilePrehashed(ctx, r.Peer, f, r.Name, r.MIME)
	case "snapshot":
		return s.engine.SendSnapshot(ctx, r.Peer, f, r.Name, r.MIME, r.Version)
	case "stream":
		st, err := f.Stat()
		if err != nil {
			return err
		}
		return s.engine.SendStream(ctx, r.Peer, r.Name, r.MIME, st.Size(), f)
	}
	return s.engine.SendOpenFile(ctx, r.Peer, f, r.Name, r.MIME)
}
