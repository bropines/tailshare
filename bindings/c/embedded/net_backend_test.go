// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestNetworkLoginShutdown(t *testing.T) {
	old := loginTSNet
	ready := make(chan struct{})
	loginTSNet = func(ctx context.Context, _ string, _ loginRequest, show func(string)) any {
		show("https://login.tailscale.com/a/test")
		close(ready)
		<-ctx.Done()
		return nil
	}
	defer func() { loginTSNet = old }()
	h, s := fixture(t, config{Profile: filepath.Join(t.TempDir(), "profile")})
	if s.call([]byte(`{"op":"network_login","auth_key":"denied"}`)).Code != "invalid" {
		t.Fatal("inline key permitted")
	}
	login := []byte(`{"op":"network_login"}`)
	if r := s.call(login); r.Code != "ok" {
		t.Fatal(r.Code)
	}
	<-ready
	if !s.netStatus().(networkLogin).Pending || s.netStatus().(networkLogin).URL == "" {
		t.Fatal("missing login URL")
	}
	if r := s.call(login); r.Code != "busy" {
		t.Fatal("parallel login request")
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 100 {
				s.call([]byte(`{"op":"network_status"}`))
			}
		})
	}
	if shutdown(h) != ok {
		t.Fatal("shutdown")
	}
	wg.Wait()
	if s.netStatus().(networkLogin).URL != "" {
		t.Fatal("login URL survived cancellation")
	}
}

func TestNetworkSecretsAndMode(t *testing.T) {
	if _, rc := open(encode(t, config{Profile: filepath.Join(t.TempDir(), "invalid"), Network: &networkConfig{Mode: "unknown"}})); rc != invalid {
		t.Fatal("mode")
	}
	if openTSNet == nil {
		if _, rc := open(encode(t, config{Profile: filepath.Join(t.TempDir(), "lite"), Network: &networkConfig{Mode: "tsnet"}})); rc != invalid {
			t.Fatal("fallback to plaintext transport")
		}
	}
	root := filepath.Join(t.TempDir(), "profile")
	_, s := fixture(t, config{Profile: root})
	for range 2 {
		key := filepath.Join(root, "tsnet.auth")
		if err := os.WriteFile(key, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(key)
		if err != nil || !s.networkSecret(st) {
			t.Fatal("rotated authentication key unprotected")
		}
		if err := os.Remove(key); err != nil {
			t.Fatal(err)
		}
	}
}
