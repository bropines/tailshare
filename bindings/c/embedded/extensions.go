// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/bropines/tailshare/extensions"
	"strings"
	"sync"
)

type hostField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}
type hostExtension struct {
	Name        string          `json:"name"`
	Permission  string          `json:"permission"`
	Description string          `json:"description"`
	Kind        extensions.Kind `json:"kind"`
	Fields      []hostField     `json:"fields,omitempty"`
}
type hostCall struct {
	claimed bool
	ctx     context.Context
	request extensions.Request
	done    chan json.RawMessage
}
type extensionState struct {
	mu    sync.Mutex
	calls map[string]*hostCall

	backend  extensions.Backend
	registry *extensions.Registry
}
type approvalKey struct{}

func (s *instance) initExtensions(names []string, host []hostExtension) bool {
	if len(names)+len(host) == 0 {
		return true
	}
	reg := extensions.New(func(ctx context.Context, _ extensions.Request) bool { return ctx.Value(approvalKey{}) == true })
	for _, name := range names {
		cap := extensions.Capability{ID: name, Version: 1, Kind: extensions.Provider, Permission: "statistics.read", Description: "Read local engine statistics"}
		switch name {
		case "sdk.activity", "sdk.resources", "sdk.storage":
		case "sdk.trim":
			cap.Kind = extensions.Action
			cap.Permission = "resources.trim"
			cap.Description = "Release idle buffers"
		default:
			return false
		}
		cap.Handler = func(ctx context.Context, _ extensions.Request) (json.RawMessage, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			switch name {
			case "sdk.activity":
				return json.Marshal(s.engine.Activity())
			case "sdk.storage":
				return json.Marshal(s.engine.Storage())
			case "sdk.trim":
				s.budget.Trim()
			}
			return json.Marshal(s.budget.Stats())
		}
		if reg.Register(cap) != nil || reg.Grant(s.pin, name, 1, cap.Permission) != nil {
			return false
		}
	}
	if len(host) > 32 {
		return false
	}
	for _, h := range host {
		if !strings.HasPrefix(h.Name, "host.") {
			return false
		}
		c := extensions.Capability{ID: h.Name, Version: 1, Kind: h.Kind, Permission: h.Permission, Description: h.Description, Fields: map[string]extensions.Field{}}
		if h.Kind != extensions.Event {
			c.Handler = s.ext.invoke
			c.Sensitive = true
		}
		for _, f := range h.Fields {
			if _, dup := c.Fields[f.Name]; dup {
				return false
			}
			c.Fields[f.Name] = extensions.Field{Type: f.Type, Required: f.Required}
		}
		if reg.Register(c) != nil || reg.Grant(s.pin, h.Name, 1, h.Permission) != nil {
			return false
		}
	}
	s.ext.registry = reg
	s.ext.backend = reg.Bind(s.pin)
	s.ext.calls = make(map[string]*hostCall)
	return true
}
func (s *instance) extension(r controlRequest) result {
	if s.ext.backend == nil {
		return result{Code: "unsupported"}
	}
	switch r.Op {
	case "extension_publish":
		if err := s.ext.registry.Publish(s.pin, r.Name, 1, json.RawMessage(r.Text)); err != nil {
			return result{Code: "rejected"}
		}
		return result{Code: "ok"}
	case "extension_pending", "extension_reply":
		return s.ext.dispatch(r)
	}
	if r.Op == "extension_list" {
		return reply(s.ext.backend.List(s.ctx))
	}
	if r.Op == "extension_revoke" {
		s.ext.registry.Revoke(s.pin)
		return reply(nil, nil)
	}
	if r.Text == "" {
		r.Text = "{}"
	}
	data, err := s.ext.backend.Call(context.WithValue(s.ctx, approvalKey{}, r.Allow), r.Name, 1, json.RawMessage(r.Text))
	if err != nil {
		return result{Code: "rejected"}
	}
	return reply(data, nil)
}

// Cross the FFI boundary only through bounded request/response messages.
// The host never registers native function pointers with the Go runtime.
func (e *extensionState) invoke(ctx context.Context, r extensions.Request) (json.RawMessage, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	call := &hostCall{ctx: ctx, request: r, done: make(chan json.RawMessage, 1)}
	e.mu.Lock()
	e.calls[id] = call
	e.mu.Unlock()
	defer func() { e.mu.Lock(); delete(e.calls, id); e.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case raw := <-call.done:
		if raw == nil {
			return nil, extensions.ErrDenied
		}
		return raw, nil
	}
}
func (e *extensionState) dispatch(r controlRequest) result {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r.Op == "extension_pending" {
		for id, c := range e.calls {
			if c.claimed || c.ctx.Err() != nil {
				continue
			}
			c.claimed = true
			return result{Code: "ok", ID: id, Data: map[string]any{"name": c.request.ID, "permission": c.request.Permission, "arguments": c.request.Arguments}}
		}
		return result{Code: "pending"}
	}
	c := e.calls[r.ID]
	if c == nil || !c.claimed || c.ctx.Err() != nil {
		return result{Code: "rejected"}
	}
	var raw json.RawMessage
	if r.Allow {
		if len(r.Text) > extensions.MaxBytes || !json.Valid([]byte(r.Text)) {
			return result{Code: "invalid"}
		}
		raw = json.RawMessage(r.Text)
	}
	delete(e.calls, r.ID)
	c.done <- raw
	return result{Code: "ok"}
}
