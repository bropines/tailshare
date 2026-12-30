// Package agent connects opt-in SDK capabilities to the local MCP channel.
// Importing this package neither grants permissions nor starts a listener.
package agent

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
	x "github.com/bropines/tailshare/extensions"
	"github.com/bropines/tailshare/internal/core"
)

// Resources reports aggregate SDK counters, without file or peer identifiers.
func Resources(b *ts.ResourceBudget) x.Capability {
	return x.Capability{ID: "sdk.resources", Version: 1, Kind: x.Provider, Description: "Read current TailShare resource budget counters", Permission: "resources.read",
		Handler: func(context.Context, x.Request) (json.RawMessage, error) {
			if b == nil {
				return nil, x.ErrDenied
			}
			return json.Marshal(b.Stats())
		}}
}

// Peer binds a trusted, fixed local alias and a stable SDK peer ID. Use a
// separate grant for every action and destination. Never reuse an alias for
// another destination within a profile. Consent UI must show the destination.
type Peer struct {
	alias, id, pin string
	service        *daemon.Service
}

// ForPeer snapshots a paired destination from the service's own allowlist.
func ForPeer(s *daemon.Service, alias string) (Peer, error) {
	if s == nil || alias != strings.ToLower(alias) || len(alias) > 49 {
		return Peer{}, x.ErrInvalid
	}
	id, pin, ok := s.PeerTarget(alias)
	if !ok {
		return Peer{}, x.ErrDenied
	}
	return Peer{alias, id, pin, s}, nil
}

func (p Peer) tool(name, permission, description string, fields map[string]x.Field, fn func(context.Context, x.Request) (json.RawMessage, error)) x.Capability {
	c := x.Capability{ID: name + "." + p.alias, Version: 1, Kind: x.Action, Description: description + " (" + p.alias + ")", Permission: permission, Fields: fields}
	if p.service != nil {
		c.Handler = func(ctx context.Context, r x.Request) (json.RawMessage, error) {
			id, pin, ok := p.service.PeerTarget(p.alias)
			if !ok || id != p.id || pin != p.pin {
				return nil, x.ErrDenied
			}
			return fn(core.WithTarget(ctx, id, pin), r)
		}
	}
	return c
}

func (p Peer) SendText() x.Capability {
	return p.tool("send.text", "text.send", "Send text to paired device", map[string]x.Field{"text": {Type: "string", Required: true}}, func(ctx context.Context, r x.Request) (json.RawMessage, error) {
		if err := p.service.Engine().SendText(ctx, p.id, r.Arguments["text"].(string)); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"delivered":true}`), nil
	})
}

func (p Peer) SendLink() x.Capability {
	return p.tool("send.link", "link.send", "Send a link to paired device", map[string]x.Field{"url": {Type: "string", Required: true}}, func(ctx context.Context, r x.Request) (json.RawMessage, error) {
		if err := p.service.Engine().SendLink(ctx, p.id, r.Arguments["url"].(string)); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"delivered":true}`), nil
	})
}

// Selection resolves a host-issued single-use token scoped to the principal
// and destination. It must not interpret arbitrary paths or URLs. The user
// must approve the actual selected file. Ownership passes to the handler.
type Selection func(ctx context.Context, principal, peer, token string) (*os.File, string, error)

// Enqueue queues a snapshot. A committed job survives agent disconnection.
func (p Peer) Enqueue(open Selection) x.Capability {
	return p.tool("outbox.enqueue", "outbox.enqueue", "Queue one selected file for delivery", map[string]x.Field{"selection": {Type: "string", Required: true}}, func(ctx context.Context, r x.Request) (json.RawMessage, error) {
		token := r.Arguments["selection"].(string)
		if open == nil || !validToken(token) {
			return nil, x.ErrDenied
		}
		f, name, err := open(ctx, r.Principal, p.id, token)
		if f != nil {
			defer f.Close()
		}
		if err != nil || f == nil {
			return nil, x.ErrDenied
		}
		job, err := p.service.Enqueue(ctx, p.id, f, name, time.Time{}, 0)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]string{"job": job.ID})
	})
}

func validToken(s string) bool {
	if len(s) < 16 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// Probe asks the selected device for supported transfer features.
func (p Peer) Probe() x.Capability {
	c := p.tool("peer.probe", "peer.probe", "Probe transfer support", nil, func(ctx context.Context, _ x.Request) (json.RawMessage, error) {
		v, err := p.service.Engine().PeerCapabilities(ctx, p.id)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	})
	c.Kind = x.Provider
	return c
}

// Activity is an opt-in provider for hosts without a shared resource budget.
func Activity(e *ts.Engine) x.Capability {
	return x.Capability{ID: "sdk.activity", Version: 1, Kind: x.Provider, Description: "Read current transfer slot and queue counts", Permission: "activity.read", Handler: func(context.Context, x.Request) (json.RawMessage, error) {
		if e == nil {
			return nil, x.ErrDenied
		}
		return json.Marshal(e.Activity())
	}}
}
