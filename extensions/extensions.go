// SPDX-License-Identifier: BSD-3-Clause

// Package extensions exposes optional, host-registered operations to an
// authenticated principal. It loads no executable code and opens no sockets.
package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrDenied  = errors.New("extension access denied")
	ErrInvalid = errors.New("invalid extension request")
	ErrBusy    = errors.New("extension limit reached")
)

const (
	MaxBytes        = 2048
	maxCapabilities = 64
	maxPrincipals   = 64
	maxActive       = 16
	maxPerPrincipal = 4
)

type Kind string

const (
	Provider Kind = "provider"
	Action   Kind = "action"
	Event    Kind = "event"
)

type Backend interface {
	List(context.Context) ([]Descriptor, error)
	Call(context.Context, string, int, json.RawMessage) (json.RawMessage, error)
}

type Descriptor struct {
	ID          string          `json:"id"`
	Version     int             `json:"version"`
	Kind        Kind            `json:"kind"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Permission  string          `json:"permission"`
}

type Request struct {
	Principal  string
	ID         string
	Version    int
	Kind       Kind
	Permission string
	Arguments  map[string]any
}

type Capability struct {
	ID          string
	Version     int
	Kind        Kind
	Description string
	Permission  string
	// Sensitive requires fresh consent on every call. Actions always require it.
	Sensitive bool
	Fields    map[string]Field
	// Handler must honor cancellation and enforce resource-specific policies.
	// Event capabilities use Publish instead.
	Handler func(context.Context, Request) (json.RawMessage, error)
}

type key struct {
	id      string
	version int
}
type entry struct {
	desc Descriptor
	cap  Capability
}
type grant struct {
	ctx     context.Context
	cancel  context.CancelFunc
	latest  json.RawMessage
	cursor  int64
	changed chan struct{}
}
type identity struct {
	name   string
	grants map[key]*grant
	active int
}

// Registry is initialized by New. Grants and events exist only in memory.
type Registry struct {
	mu         sync.Mutex
	entries    map[key]entry
	principals map[string]*identity
	consent    func(context.Context, Request) bool
	active     int
	aclStarted bool // no startup policy after granting, binding, or successful LoadACL
}

// New starts empty. A nil consent function disables all consent-gated calls.
func New(consent func(context.Context, Request) bool) *Registry {
	return &Registry{entries: make(map[key]entry), principals: make(map[string]*identity), consent: consent}
}

func validID(s string) bool {
	if len(s) == 0 || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
func validPrincipal(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
func clean(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

// Register fixes a capability's meaning for this registry's lifetime.
func (r *Registry) Register(c Capability) error {
	if !validID(c.ID) || !validID(c.Permission) || c.Version < 1 || c.Version > 65535 || len(c.Description) > 256 || !clean(c.Description) {
		return ErrInvalid
	}
	switch c.Kind {
	case Event:
		if c.Handler != nil || len(c.Fields) > 0 {
			return ErrInvalid
		}
		c.Fields = map[string]Field{"cursor": {Type: "integer"}, "waitSeconds": {Type: "integer"}}
	case Provider, Action:
		if c.Handler == nil {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	fields, schema, err := inputSchema(c.Fields)
	if err != nil {
		return err
	}
	c.Fields = fields
	d := Descriptor{c.ID, c.Version, c.Kind, c.Description, schema, c.Permission}
	encoded, err := json.Marshal(d)
	if err != nil || len(encoded) > MaxBytes {
		return ErrInvalid
	}
	k := key{c.ID, c.Version}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, present := r.entries[k]; present {
		return ErrInvalid
	}
	if len(r.entries) >= maxCapabilities {
		return ErrBusy
	}
	r.entries[k] = entry{d, c}
	return nil
}

// Grant requires the registered permission to match exactly. A repeated grant
// neither resets an event cursor nor invalidates an in-flight call.
func (r *Registry) Grant(principal, id string, version int, permission string) error {
	k := key{id, version}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[k]
	if !validPrincipal(principal) || !ok || e.desc.Permission != permission {
		return ErrDenied
	}
	r.aclStarted = true
	p := r.principals[principal]
	if p == nil {
		if len(r.principals) >= maxPrincipals {
			return ErrBusy
		}
		p = &identity{name: principal, grants: make(map[key]*grant)}
		r.principals[principal] = p
	}
	if p.grants[k] == nil {
		ctx, cancel := context.WithCancel(context.Background())
		p.grants[k] = &grant{ctx: ctx, cancel: cancel, changed: make(chan struct{})}
	}
	return nil
}

// Revoke retires every existing binding for the principal, even if re-granted.
func (r *Registry) Revoke(principal string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.principals[principal]; p != nil {
		for _, g := range p.grants {
			g.cancel()
		}
		clear(p.grants)
		delete(r.principals, principal)
	}
}

// RevokeGrant cancels calls using this grant. Removing the last grant also
// retires all existing bindings for the principal.
func (r *Registry) RevokeGrant(principal, id string, version int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key{id, version}
	if p := r.principals[principal]; p != nil {
		if g := p.grants[k]; g != nil {
			g.cancel()
			delete(p.grants, k)
		}
		if len(p.grants) == 0 {
			delete(r.principals, principal)
		}
	}
}

type bound struct {
	r *Registry
	p *identity
}

// Bind must be called after authentication and granting access. Never take
// the principal from the request body. Unknown bindings stay denied.
func (r *Registry) Bind(principal string) Backend {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aclStarted = true
	return bound{r, r.principals[principal]}
}

func (b bound) validLocked() bool { return b.p != nil && b.r.principals[b.p.name] == b.p }
func (b bound) List(ctx context.Context) ([]Descriptor, error) {
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !b.validLocked() {
		return nil, ErrDenied
	}
	result := make([]Descriptor, 0, len(b.p.grants))
	for k := range b.p.grants {
		e := b.r.entries[k]
		if (e.cap.Kind == Action || e.cap.Sensitive) && b.r.consent == nil {
			continue
		}
		d := e.desc
		d.InputSchema = append(json.RawMessage(nil), d.InputSchema...)
		result = append(result, d)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ID == result[j].ID {
			return result[i].Version < result[j].Version
		}
		return result[i].ID < result[j].ID
	})
	return result, nil
}

func (b bound) acquire(k key) (Capability, *grant, error) {
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	if !b.validLocked() || b.p.grants[k] == nil {
		return Capability{}, nil, ErrDenied
	}
	if b.r.active >= maxActive || b.p.active >= maxPerPrincipal {
		return Capability{}, nil, ErrBusy
	}
	b.r.active++
	b.p.active++
	return b.r.entries[k].cap, b.p.grants[k], nil
}
func (b bound) release() {
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	b.r.active--
	b.p.active--
}

func (b bound) Call(parent context.Context, id string, version int, raw json.RawMessage) (result json.RawMessage, err error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	c, g, err := b.acquire(key{id, version})
	if err != nil {
		return nil, err
	}
	defer b.release()
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	stop := context.AfterFunc(g.ctx, cancel)
	defer stop()
	check := func() error {
		if g.ctx.Err() != nil {
			return ErrDenied
		}
		return ctx.Err()
	}
	defer func() {
		// Do not leak handler errors, panics or late results to the caller.
		if recover() != nil {
			result, err = nil, ErrDenied
		}
		if failure := check(); failure != nil {
			result, err = nil, failure
		}
	}()
	args, err := parseArguments(raw, c.Fields)
	if err != nil {
		return nil, err
	}
	req := Request{b.p.name, id, version, c.Kind, c.Permission, args}
	if err = check(); err != nil {
		return nil, err
	}
	if c.Sensitive || c.Kind == Action {
		if b.r.consent == nil || !b.r.consent(ctx, copyRequest(req)) {
			return nil, ErrDenied
		}
		if err = check(); err != nil {
			return nil, err
		}
	}
	if c.Kind == Event {
		return b.r.poll(ctx, g, args)
	}
	out, err := c.Handler(ctx, req)
	if err != nil {
		if errors.Is(err, ErrBusy) {
			return nil, ErrBusy
		}
		if errors.Is(err, ErrInvalid) {
			return nil, ErrInvalid
		}
		return nil, ErrDenied
	}
	return object(out)
}
