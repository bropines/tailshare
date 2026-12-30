//go:build cgo

// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
)

func TestPrivateSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	dir := t.TempDir()
	clientPath := filepath.Join(dir, "client")
	client, err := ts.LoadIdentity(clientPath)
	if err != nil {
		t.Fatal(err)
	}
	server, err := ts.LoadIdentity(filepath.Join(dir, "server"))
	if err != nil {
		t.Fatal(err)
	}
	q := request{Peer: "server", Pin: ts.Fingerprint(server), Identity: clientPath, Address: "100.100.1.1", Approved: true, Limit: 1 << 20, Expires: time.Now().Add(time.Minute).Unix()}
	for _, bad := range []func(*request){
		func(q *request) { q.Approved = false }, func(q *request) { q.Address = "127.0.0.1" }, func(q *request) { q.Pin = "" }, func(q *request) { q.Expires = 0 },
	} {
		modified := q
		bad(&modified)
		if _, err := modified.config(); err == nil {
			t.Fatal("accepted invalid grant")
		}
	}
	cfg, err := q.config()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	}
	pin := ts.Fingerprint(client)
	host, err := ts.New(ts.Config{Certificate: server, Pin: func(string) string { return pin }, Identify: func(context.Context, net.Conn) (string, error) { return "client", nil }, Dial: func(context.Context, string) (net.Conn, error) { return nil, ts.ErrUntrusted }, Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	go host.Serve(listener)
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, []byte("trusted"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := host.PublishDrive(ctx, "client", pin, []ts.Item{{Name: "dir/file", Path: source}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	wrong := cfg
	wrong.Pin = func(string) string { return strings.Repeat("0", 64) }
	if _, err := run(ctx, q, wrong); err == nil {
		t.Fatal("wrong pin")
	}
	data, err := run(ctx, q, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var rows []ts.DriveEntry
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 {
		t.Fatal("catalog")
	}
	q.Entry = &rows[0]
	q.Destination = filepath.Join(dir, "new")
	if _, err := run(ctx, q, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx, q, cfg); err == nil {
		t.Fatal("overwritten")
	}
	if b, err := os.ReadFile(q.Destination); err != nil || string(b) != "trusted" {
		t.Fatal("wrong contents")
	}
	q.Destination = filepath.Join(dir, "stale")
	if err := os.WriteFile(source, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx, q, cfg); err == nil {
		t.Fatal("stale bytes")
	}
	if _, err := os.Stat(q.Destination); !os.IsNotExist(err) {
		t.Fatal("partial retained")
	}
	host.StopDrive()
	if _, err := run(ctx, q, cfg); err == nil {
		t.Fatal("revoked")
	}
}
