// SPDX-License-Identifier: BSD-3-Clause

package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testCapability() Capability {
	return Capability{
		ID: "example.status", Permission: "read.status", Version: 1, Kind: Provider,
		Handler: func(context.Context, Request) (json.RawMessage, error) { return json.RawMessage(`{"ok":true}`), nil },
	}
}
func bind(t *testing.T, r *Registry, c Capability) Backend {
	t.Helper()
	if err := r.Register(c); err != nil {
		t.Fatal(err)
	}
	if err := r.Grant("alice", c.ID, c.Version, c.Permission); err != nil {
		t.Fatal(err)
	}
	return r.Bind("alice")
}

func TestGrants(t *testing.T) {
	r := New(nil)
	c := testCapability()
	stale := r.Bind("alice")
	b := bind(t, r, c)
	for _, p := range []string{"", "*", "a/b", "a b", "a\n", strings.Repeat("a", 129)} {
		if err := r.Grant(p, c.ID, 1, c.Permission); err != ErrDenied {
			t.Fatal(p, err)
		}
	}
	if err := r.Grant("bob", c.ID, 1, "other"); err != ErrDenied {
		t.Fatal(err)
	}
	if err := r.Grant("bob", c.ID, 2, c.Permission); err != ErrDenied {
		t.Fatal(err)
	}
	if err := r.Register(c); err != ErrInvalid {
		t.Fatal(err)
	}
	c.Version++
	if err := r.Register(c); err != nil {
		t.Fatal(err)
	}
	for _, x := range []Backend{stale, r.Bind("bob")} {
		if _, err := x.List(t.Context()); err != ErrDenied {
			t.Fatal(err)
		}
		if _, err := x.Call(t.Context(), c.ID, 1, json.RawMessage("{}")); err != ErrDenied {
			t.Fatal(err)
		}
	}
	if _, err := b.Call(t.Context(), c.ID, 2, json.RawMessage("{}")); err != ErrDenied {
		t.Fatal(err)
	}
	if err := r.Grant("alice", c.ID, 2, c.Permission); err != nil {
		t.Fatal(err)
	}
	list, err := b.List(t.Context())
	if err != nil || len(list) != 2 || list[0].Version != 1 || list[1].Version != 2 {
		t.Fatal(list, err)
	}
	list[0].InputSchema[0] = '?'
	list, _ = b.List(t.Context())
	if !json.Valid(list[0].InputSchema) {
		t.Fatal("mutated schema")
	}
	r.RevokeGrant("alice", c.ID, 1)
	if _, err := b.Call(t.Context(), c.ID, 1, json.RawMessage("{}")); err != ErrDenied {
		t.Fatal(err)
	}
	if _, err := b.Call(t.Context(), c.ID, 2, json.RawMessage("{}")); err != nil {
		t.Fatal(err)
	}
	r.Revoke("alice")
	if err := r.Grant("alice", c.ID, 2, c.Permission); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(t.Context()); err != ErrDenied {
		t.Fatal("binding survived revocation")
	}
}

func TestStrictInput(t *testing.T) {
	c := testCapability()
	c.Fields = map[string]Field{"n": {Type: "integer", Required: true}, "flag": {Type: "boolean"}, "name": {Type: "string"}}
	c.Handler = func(_ context.Context, r Request) (json.RawMessage, error) {
		if r.Arguments["n"] != int64(1) || r.Arguments["name"] != "✓" || r.Arguments["flag"] != true {
			t.Fatal(r)
		}
		return json.RawMessage("{}"), nil
	}
	b := bind(t, New(nil), c)
	delete(c.Fields, "n")
	for _, s := range []string{`null`, `[]`, `{}`, `{"n":1,}`, `{"n":1}{}`, `{"n":1}x`, `{"n":1.0}`, `{"n":1e4}`, `{"n":9007199254740992}`, `{"n":1,"flag":null}`, `{"n":null}`, `{"n":1,"flag":1}`, `{"n":"1"}`, `{"n":1,"N":1}`, `{"n":1,"\u006e":2}`, `{"n":1,"principal":"alice"}`, `{"n":1,"name":{}}`, `{"n":1,"name":"\uD800"}`, `{"n":1,"name":"\u0000"}`, `{"n":1,"name":"\u202e"}`, "{\"n\":1,\"name\":\"\xff\"}", strings.Repeat(" ", MaxBytes) + `{"n":1}`} {
		if _, err := b.Call(t.Context(), c.ID, 1, json.RawMessage(s)); err != ErrInvalid {
			t.Fatalf("%q: %v", s, err)
		}
	}
	if _, err := b.Call(t.Context(), c.ID, 1, json.RawMessage(`{"n":1,"flag":true,"name":"✓"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestFreshConsent(t *testing.T) {
	for _, kind := range []Kind{Provider, Action, Event} {
		t.Run(string(kind), func(t *testing.T) {
			c := testCapability()
			c.Kind = kind
			c.Sensitive = kind != Action
			calls, prompts := 0, 0
			if kind == Event {
				c.Handler = nil
			} else {
				c.Handler = func(_ context.Context, q Request) (json.RawMessage, error) {
					if len(q.Arguments) > 0 {
						t.Fatal("consent changed request")
					}
					calls++
					return json.RawMessage("{}"), nil
				}
			}
			off := bind(t, New(nil), c)
			if list, err := off.List(t.Context()); len(list) != 0 || err != nil {
				t.Fatal(list, err)
			}
			if _, err := off.Call(t.Context(), c.ID, 1, json.RawMessage("{}")); err != ErrDenied {
				t.Fatal(err)
			}
			b := bind(t, New(func(_ context.Context, q Request) bool {
				if q.Principal != "alice" || q.ID != c.ID || q.Kind != kind || q.Version != 1 || q.Permission != c.Permission {
					t.Fatal(q)
				}
				q.Arguments["injected"] = true
				prompts++
				return prompts == 1
			}), c)
			if _, err := b.Call(t.Context(), c.ID, 1, json.RawMessage("{}")); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Call(t.Context(), c.ID, 1, json.RawMessage("{}")); err != ErrDenied {
				t.Fatal(err)
			}
			if prompts != 2 || kind != Event && calls != 1 {
				t.Fatal(prompts, calls)
			}
		})
	}
}

func TestRevokeAtConsent(t *testing.T) {
	c := testCapability()
	c.Kind = Action
	var r *Registry
	r = New(func(context.Context, Request) bool {
		r.Revoke("alice")
		return true
	})
	c.Handler = func(context.Context, Request) (json.RawMessage, error) {
		t.Fatal("revoked action dispatched")
		return nil, nil
	}
	b := bind(t, r, c)
	if _, err := b.Call(t.Context(), c.ID, 1, json.RawMessage("{}")); err != ErrDenied {
		t.Fatal(err)
	}
}

func TestRevocationCancelsWork(t *testing.T) {
	c := testCapability()
	entered := make(chan struct{}, maxPerPrincipal)
	c.Handler = func(ctx context.Context, _ Request) (json.RawMessage, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return json.RawMessage(`{"secret":123}`), nil
	}
	r := New(nil)
	b := bind(t, r, c)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	replies := make(chan error, maxPerPrincipal)
	for range maxPerPrincipal {
		go func() {
			data, err := b.Call(ctx, c.ID, 1, json.RawMessage("{}"))
			if data != nil {
				err = errors.New("late result")
			}
			replies <- err
		}()
	}
	for range maxPerPrincipal {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if _, err := b.Call(ctx, c.ID, 1, json.RawMessage("{}")); err != ErrBusy {
		t.Fatal(err)
	}
	r.Revoke("alice")
	for range maxPerPrincipal {
		select {
		case err := <-replies:
			if err != ErrDenied {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestHandlerFailures(t *testing.T) {
	var n atomic.Int32
	c := testCapability()
	c.Handler = func(context.Context, Request) (json.RawMessage, error) {
		switch n.Add(1) {
		case 1:
			return nil, errors.New("private data")
		case 2:
			panic("private data")
		case 3:
			return nil, fmt.Errorf("private: %w", ErrBusy)
		case 4:
			return nil, fmt.Errorf("private: %w", ErrInvalid)
		case 5:
			return json.RawMessage("[]"), nil
		case 6:
			return json.RawMessage(strings.Repeat("x", MaxBytes+1)), nil
		case 7:
			return json.RawMessage(`{"x":"` + strings.Repeat("<", 1000) + `"}`), nil
		}
		return json.RawMessage("{}"), nil
	}
	b := bind(t, New(nil), c)
	for _, want := range []error{ErrDenied, ErrDenied, ErrBusy, ErrInvalid, ErrInvalid, ErrInvalid, ErrInvalid, nil} {
		out, err := b.Call(t.Context(), c.ID, 1, json.RawMessage("{}"))
		if err != want || err != nil && out != nil {
			t.Fatal(out, err, want)
		}
	}
}

func TestEventIsolation(t *testing.T) {
	c := testCapability()
	c.Kind = Event
	c.Handler = nil
	r := New(nil)
	alice := bind(t, r, c)
	publish := func(p string, data string) error { return r.Publish(p, c.ID, 1, json.RawMessage(data)) }
	if err := publish("bob", "{}"); err != ErrDenied {
		t.Fatal(err)
	}
	if err := r.Grant("bob", c.ID, 1, c.Permission); err != nil {
		t.Fatal(err)
	}
	bob := r.Bind("bob")
	call := func(b Backend, args, want string) {
		t.Helper()
		result, err := b.Call(t.Context(), c.ID, 1, json.RawMessage(args))
		if err != nil || string(result) != want {
			t.Fatal(string(result), err)
		}
	}
	for _, args := range []string{`{"cursor":-1}`, `{"cursor":1}`, `{"waitSeconds":16}`, `{"waitSeconds":-1}`} {
		if _, err := bob.Call(t.Context(), c.ID, 1, json.RawMessage(args)); err != ErrInvalid {
			t.Fatal(args, err)
		}
	}
	for _, data := range []string{"{}", `{"secret":1}`} {
		if err := publish("alice", data); err != nil {
			t.Fatal(err)
		}
	}
	call(alice, "{}", `{"cursor":2,"event":{"secret":1}}`)
	call(alice, `{"cursor":2}`, `{"cursor":2}`)
	call(bob, "{}", `{"cursor":0}`)
	r.RevokeGrant("alice", c.ID, 1)
	if err := r.Grant("alice", c.ID, 1, c.Permission); err != nil {
		t.Fatal(err)
	}
	call(r.Bind("alice"), "{}", `{"cursor":0}`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := bob.Call(ctx, c.ID, 1, json.RawMessage(`{"waitSeconds":15}`)); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	go func() { _ = publish("bob", `{"ok":true}`) }()
	call(bob, `{"waitSeconds":1}`, `{"cursor":1,"event":{"ok":true}}`)
}

func TestOutputEnvelope(t *testing.T) {
	for _, s := range []string{
		`{"ok":1,"ok":2}`, `{"list":[{"a":1,"\u0061":2}]}`, `{"n":"\uD800"}`,
		`{"a":` + strings.Repeat("[", 17) + strings.Repeat("]", 17) + "}",
	} {
		if _, err := object(json.RawMessage(s)); err != ErrInvalid {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if _, err := object(json.RawMessage(`{"items":[{"x":1},{"x":2}]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestRegistration(t *testing.T) {
	r := New(nil)
	c := testCapability()
	for _, id := range []string{"", "0name", "a b", "a/b", "a*", "a\n", "Ä", strings.Repeat("x", 65)} {
		c.ID = id
		if err := r.Register(c); err != ErrInvalid {
			t.Fatalf("%q: %v", id, err)
		}
	}
	c = testCapability()
	for _, name := range []string{"", "__proto__", "constructor", "1name", "name-1", "name.1", "bad\nname", "Ä"} {
		c.Fields = map[string]Field{name: {Type: "integer"}}
		if err := r.Register(c); err != ErrInvalid {
			t.Fatalf("%q: %v", name, err)
		}
	}
	c.Fields = map[string]Field{"nested": {Type: "object"}}
	if err := r.Register(c); err != ErrInvalid {
		t.Fatal(err)
	}
	c.Fields = nil
	for i := range maxCapabilities {
		c.ID = fmt.Sprintf("id%d", i)
		if err := r.Register(c); err != nil {
			t.Fatal(err)
		}
	}
	c.ID = "limit"
	if err := r.Register(c); err != ErrBusy {
		t.Fatal(err)
	}
}
