package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

func TestRuleLimits(t *testing.T) {
	base := "--peer phone --kind image --max-bytes 42 --ttl 1h"
	if _, err := parseRule(strings.Fields(base)); err == nil {
		t.Fatal("missing explicit consent")
	}
	base += " --accept"
	r, err := parseRule(strings.Fields(base))
	if err != nil || r.Remaining != 1 || !r.Expires.After(time.Now()) {
		t.Fatal(r, err)
	}
	for _, bad := range []string{"--peer lan:abc", "--kind stream", "--kind batch", "--kind wifi", "--kind link", "--kind text", "--ttl 0s", "--ttl 25h", "--max-bytes 0", "--max-bytes 1099511627777", "--count 0", "--count 101", "--stdout", "--output x", "extra"} {
		if _, err := parseRule(strings.Fields(base + " " + bad)); err == nil {
			t.Error(bad)
		}
	}
}

func TestReceiveRule(t *testing.T) {
	old := storageRoot
	storageRoot = t.TempDir()
	defer func() { storageRoot = old }()
	n, api := testNetwork(t)
	dir, err := configDir(n.profile)
	if err != nil {
		t.Fatal(err)
	}
	pins, err := openPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	command := func(line string) error {
		out.Reset()
		return rulesCLI(t.Context(), api, strings.Fields(line), &out, io.Discard)
	}
	const create = "create --peer phone --kind file --max-bytes 99 --ttl 30m --count 2 --accept"
	if !errors.Is(command(create), tailshare.ErrUntrusted) {
		t.Fatal("unpaired peer")
	}
	pin := strings.Repeat("a", 64)
	if err = pins.update("phone", pin); err != nil {
		t.Fatal(err)
	}
	if err = command(create); err != nil {
		t.Fatal(err)
	}
	var r receiveRule
	if err = json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), ruleKey{}, r)
	if err = checkRuleBinding(ctx, n.profile, "phone", pin, r.Self); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		args := []string{n.profile, "phone", pin, r.Self}
		args[i] = "changed"
		if !errors.Is(checkRuleBinding(ctx, args[0], args[1], args[2], args[3]), tailshare.ErrUntrusted) {
			t.Fatal(i)
		}
	}
	if err = consumeRule(ctx); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(consumeRule(ctx), tailshare.ErrRejected) {
		t.Fatal("stale snapshot")
	}
	if err = command("list"); err != nil {
		t.Fatal(err)
	}
	var rs ruleSet
	if err = json.Unmarshal(out.Bytes(), &rs); err != nil || rs[r.ID].Remaining != 1 {
		t.Fatal(err, rs)
	}
	ctx = context.WithValue(t.Context(), ruleKey{}, rs[r.ID])
	if err = consumeRule(ctx); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(consumeRule(ctx), tailshare.ErrRejected) {
		t.Fatal("exhausted rule")
	}
	if err = command(create); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(t.Context(), ruleKey{}, r)
	if err = pins.update("phone", ""); err != nil {
		t.Fatal(err)
	}
	if err = pins.update("phone", strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(command("run "+r.ID), tailshare.ErrUntrusted) || !errors.Is(consumeRule(ctx), tailshare.ErrUntrusted) {
		t.Fatal("repinned peer")
	}
	if err = command("remove " + r.ID); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(consumeRule(ctx), tailshare.ErrRejected) {
		t.Fatal("removed rule")
	}
	r.Expires = time.Now().UTC().Add(-time.Minute)
	if _, err = withRules(dir, n.profile, func(rs ruleSet) error { rs[r.ID] = r; return nil }); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(command("run "+r.ID), tailshare.ErrExpired) {
		t.Fatal("expired rule")
	}
}
