package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bropines/tailshare"
)

// Deliberately separate from native tools. The browser never supplies a tool
// name or options, and neither native stdout nor error text is forwarded.
type webSummary struct {
	QUIC, Prehash, Compression, Eco bool
	QueueKnown                      bool
	Jobs, Groups                    int
}

type webDiagnostic struct {
	request, peer, fp, cmd string
	expires                time.Time
	Done, OK               bool
	Summary                *webSummary `json:",omitempty"`
}

func (d *webDiagnostic) valid(s *webState) bool {
	return d != nil && time.Now().Before(d.expires) && (d.peer == "" || s.drivePeer(d.peer, d.fp))
}

func (s *webState) finishDiagnostic(e webEvent) {
	d := s.diagnostic
	if !d.valid(s) || d.Done || e.Request != d.request {
		return
	}
	d.Done = true
	if e.Type != "web-result" || e.Action != d.cmd {
		return
	}
	switch d.cmd {
	case "web-status":
		d.Summary = e.Summary
		d.OK = e.Summary != nil
	case "web-probe":
		d.OK = e.Peer == d.peer
	}
}

// openOutbox also recovers stale snapshots. This read-only summary instead
// checks the profile of an atomically replaced file and counts entries.
func webQueueSummary(dir, profile string, summary *webSummary) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	st, err := root.Lstat("outbox.json")
	if errors.Is(err, os.ErrNotExist) {
		summary.QueueKnown = true
		return
	}
	const limit = 4 << 20
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return
	}
	f, err := root.Open("outbox.json")
	if err != nil {
		return
	}
	defer f.Close()
	// Group values are arrays. Ignore their contents entirely.
	var counts struct {
		Profile string
		Items   []struct{}
		Groups  map[string][]struct{}
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &counts) != nil || counts.Profile != profile || counts.Groups == nil {
		return
	}
	summary.QueueKnown = true
	summary.Jobs, summary.Groups = len(counts.Items), len(counts.Groups)
}

func startWebDiagnostic(s *guiSession, c uiCommand, workers *sync.WaitGroup, results chan<- uiMsg) error {
	if !c.Accepted || !requestID.MatchString(c.Request) || s.local != nil {
		return errUsage
	}
	switch c.Cmd {
	case "web-status":
		if c.ID != "" || c.FP != "" || c.Value != "" {
			return errUsage
		}
	case "web-probe":
		if c.ID == "" || !validPin(c.FP) || s.pins.get(c.ID) != c.FP || !(c.Value == "tcp" || c.Value == "quic" && quicAvailable) {
			return errUsage
		}
	default:
		return errUsage
	}
	p := s.prefs
	summary := webSummary{QUIC: p.QUIC && quicAvailable, Prehash: p.Prehash, Compression: p.Compression, Eco: p.Eco}
	workers.Go(func() {
		ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		defer cancel()
		m := correlated(c.Request, uiMsg{"type": "web-result", "action": "error"})
		if c.Cmd == "web-status" {
			webQueueSummary(s.dir, s.network.profile, &summary)
			m["action"], m["summary"] = c.Cmd, summary
		} else if webProbe(ctx, s, c) == nil {
			m["action"], m["peer"] = c.Cmd, c.ID
		}
		select {
		case results <- m:
		case <-s.ctx.Done():
		}
	})
	return nil
}

func webProbe(ctx context.Context, s *guiSession, c uiCommand) error {
	n := s.network
	st, err := n.status(ctx)
	if err != nil {
		return err
	}
	target, err := peer(st, c.ID)
	if err != nil || !target.Online {
		return tailshare.ErrUntrusted
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(s.dir, "identity.pem"))
	if err != nil || tailshare.Fingerprint(cert) != s.fp {
		return tailshare.ErrUntrusted
	}
	cfg := tailshare.Config{Authorize: profileACL(s.dir), Certificate: cert, Dial: n.dial, Identify: n.identify, ValidateReuse: n.validateReuse, Event: func(tailshare.Event) {}, Pin: func(id string) string {
		pins, err := openPins(s.dir)
		if err != nil || id != c.ID || pins.get(id) != c.FP || s.pins.get(id) != c.FP {
			return ""
		}
		return c.FP
	}}
	if c.Value == "quic" && quicAvailable {
		pool := enableQUIC(n, &cfg)
		defer pool.Close()
	}
	engine, err := tailshare.New(cfg)
	if err != nil {
		return err
	}
	defer engine.Close()
	return engine.Probe(ctx, c.ID)
}
