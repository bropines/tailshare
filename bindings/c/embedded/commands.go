package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
)

type request struct {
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
	Code    string `json:"code"`
	ID      string `json:"id,omitempty"`
	Pin     string `json:"pin,omitempty"`
	Address string `json:"address,omitempty"`
	Event   *event `json:"event,omitempty"`
}

type event struct {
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

type job struct{ cancel, discard context.CancelFunc }

// Allocate one terminal event slot per announced offer and active send.
// The bounded queue cannot block an engine callback. New offers which can't
// be announced are left to expire. No implicit consent or lost result.
func (s *instance) free() int {
	return cap(s.events) - len(s.events) - len(s.outgoing) - len(s.incoming)
}
func (s *instance) notify(v ts.Event) {
	ev := event{Type: v.Type, ID: v.ID, Peer: v.PeerID, Kind: v.Kind, Outgoing: v.Outgoing, Name: v.Name, MIME: v.MIME, Path: v.Path, Text: v.Text, Total: v.Total, Done: v.Done, Rate: v.BytesPerSecond}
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
		if _, ok := s.outgoing[ev.ID]; !ok || s.free() <= 16 {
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
	}
	s.events <- ev
}

func (s *instance) call(data []byte) result {
	var r request
	if !decode(data, &r) {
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
	case "send":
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
	case "file":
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
	s.outgoing[id] = job{cancel, discard}
	s.workers.Go(func() {
		defer cancel()
		var err error
		switch r.Kind {
		case "file":
			err = s.sendFile(ctx, r)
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
		delete(s.outgoing, id)
		s.events <- v
		s.mu.Unlock()
	})
	return result{Code: "ok", ID: id}
}

// Hold the checked descriptor through transfer. Never stage our signing
// identity, including via a hard link or a path swap.
func (s *instance) sendFile(ctx context.Context, r request) error {
	st, err := os.Lstat(r.Path)
	if err != nil || !st.Mode().IsRegular() || os.SameFile(st, s.key) {
		return ts.ErrFile
	}
	f, err := os.Open(r.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return ts.ErrFile
	}
	return s.engine.SendOpenFile(ctx, r.Peer, f, r.Name, r.MIME)
}
