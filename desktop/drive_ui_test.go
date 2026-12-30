package main

import (
	"context"
	"github.com/bropines/tailshare"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestPanelOffline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	private := t.TempDir()
	a, err := tailshare.LoadIdentity(filepath.Join(private, "a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := tailshare.LoadIdentity(filepath.Join(private, "b"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg := tailshare.Config{Certificate: a, Pin: func(string) string { return tailshare.Fingerprint(b) }, Identify: func(context.Context, net.Conn) (string, error) { return "peer", nil }, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
	}, Event: func(tailshare.Event) {}}
	server, err := tailshare.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go server.Serve(ln)
	cfg.Certificate = b
	cfg.Pin = func(string) string { return tailshare.Fingerprint(a) }
	client, err := tailshare.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	folder := filepath.Join(t.TempDir(), "tree")
	if err = os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(folder, "demo.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(private, "profile")
	if err = os.Mkdir(profile, 0700); err != nil {
		t.Fatal(err)
	}
	pin := tailshare.Fingerprint(b)
	if err := shareTree(ctx, server, profile, "peer", pin, private, time.Minute, func() error { t.Error("shared keys"); return nil }); err == nil {
		t.Fatal("exposed private dir")
	}
	published := make(chan error, 1)
	life, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		published <- shareTree(life, server, profile, "peer", pin, folder, time.Minute, func() error { published <- nil; return nil })
	}()
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	session := &guiSession{ctx: ctx, prefs: settings{Disk: 8, RAM: 1, Prefetch: true}, dir: profile, engine: client, pins: &pinStore{pins: map[string]string{"peer": cfg.Pin("")}}}
	panel := drivePanel{events: make(chan driveResult, 4)}
	var w sync.WaitGroup
	run := func(cmd, id string, online bool, paths ...string) uiMsg {
		t.Helper()
		c := uiCommand{Cmd: "drive-" + cmd, Value: id, Paths: paths}
		if online {
			c.ID = "peer"
			c.FP = cfg.Pin("")
		}
		if err := panel.start(session, c, &w, false); err != nil {
			t.Fatal(err)
		}
		w.Wait()
		select {
		case r := <-panel.events:
			panel.read = nil
			return r.msg
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	if err := panel.start(session, uiCommand{Cmd: "drive-list", ID: "peer"}, &w, false); err != tailshare.ErrUntrusted {
		t.Fatal(err)
	}
	m := run("list", "", true)
	rows, ok := m["items"].([]tailshare.DriveEntry)
	if !ok || len(rows) != 2 {
		t.Fatal(m)
	}
	id := rows[1].ID
	if m := run("preview", id, true); m["value"] != "hello" {
		t.Fatal(m)
	}
	if m := run("pin", id, true); m["action"] != "pin" {
		t.Fatal(m)
	}
	if runtime.GOOS != "windows" {
		if err := panel.start(session, uiCommand{Cmd: "drive-mount", ID: "peer", FP: cfg.Pin("")}, &w, false); err != nil {
			t.Fatal(err)
		}
		var result driveResult
		select {
		case result = <-panel.events:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if result.msg["action"] != "mount" {
			t.Fatal(result.msg["action"])
		}
		req, err := http.NewRequestWithContext(ctx, "GET", result.msg["value"].(string)+"tree/demo.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", "bytes=1-3")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal("DAV client failed")
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 206 || string(b) != "ell" {
			t.Fatal(resp.StatusCode, err)
		}
		if err := panel.start(session, uiCommand{Cmd: "drive-unmount"}, &w, false); err != nil {
			t.Fatal(err)
		}
		w.Wait()
		if result = <-panel.events; result.msg["action"] != "unmount" || !result.done {
			t.Fatal(result.msg["action"])
		}
	}
	stop()
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	server.Close()
	if m := run("pins", "", false); m["action"] != "pins" || len(m["items"].([]tailshare.DriveEntry)) != 1 {
		t.Fatal(m)
	}
	dst := filepath.Join(t.TempDir(), "local")
	if m := run("get", id, false, dst); m["action"] != "get" {
		t.Fatal(m)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "hello" {
		t.Fatal(err)
	}
	if m := run("get", id, false, dst); m["action"] != "error" {
		t.Fatal("overwrite", m)
	}
	if m := run("clear", "", false); m["action"] != "clear" {
		t.Fatal(m)
	}
	if m := run("preview", id, false); m["action"] != "error" {
		t.Fatal("not cleared", m)
	}
}
