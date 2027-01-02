//go:build linux && ts_omit_logtail

// SPDX-License-Identifier: BSD-3-Clause
package tsnet

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"tailscale.com/net/netns"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

func TestIsolatedNodes(t *testing.T) {
	if os.Getenv("TAILSHARE_TSNET_ISOLATED") != "1" {
		t.Skip("requires isolated loopback namespace")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("loopback only")
	}
	testEnv(t)
	netns.SetEnabled(false)
	defer netns.SetEnabled(true)
	control := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	defer control.HTTPTestServer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	makeNode := func(ephemeral bool) (*Node, Peer, Config) {
		root := t.TempDir()
		path := filepath.Join(root, "key")
		if err := os.WriteFile(path, []byte("unit-only"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg := Config{Dir: filepath.Join(root, "state"), AuthKeyFile: path, ControlURL: control.HTTPTestServer.URL, Ephemeral: ephemeral}
		// Deliberately skip the production HTTPS origin check in this network
		// namespace. Only the test fixture may address this HTTP controller.
		n, err := connect(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		status, err := n.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n, status.Self, cfg
	}
	a, aa, cfg := makeNode(false)
	b, bb, _ := makeNode(true)
	addr := netip.AddrPortFrom(bb.IPs[0], 28116).String()
	for {
		if id, err := a.PeerID(ctx, addr); err == nil && id == bb.ID {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("identity timeout")
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, err := a.Dial(ctx, "different", addr); err != ts.ErrUntrusted {
		t.Fatal("ID mismatch")
	}
	l, err := b.Listen(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := b.Listen("127.0.0.1:0"); err != ErrConfig {
		t.Fatal("native listen accepted")
	}
	certA, err := ts.LoadIdentity(filepath.Join(t.TempDir(), "a.pem"))
	if err != nil {
		t.Fatal(err)
	}
	certB, err := ts.LoadIdentity(filepath.Join(t.TempDir(), "b.pem"))
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan ts.Event, 10)
	recv, err := ts.New(ts.Config{Certificate: certB, ReceiveDir: t.TempDir(), Identify: b.Identify,
		Pin: func(id string) string {
			if id == aa.ID {
				return ts.Fingerprint(certA)
			}
			return ""
		},
		Dial:  func(context.Context, string) (net.Conn, error) { return nil, ts.ErrUntrusted },
		Event: func(e ts.Event) { events <- e }})
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	go recv.Serve(l)
	send, err := ts.New(ts.Config{Certificate: certA, ReceiveDir: t.TempDir(), Identify: a.Identify,
		Pin: func(id string) string {
			if id == bb.ID {
				return ts.Fingerprint(certB)
			}
			return ""
		},
		Dial:  func(ctx context.Context, id string) (net.Conn, error) { return a.Dial(ctx, id, addr) },
		Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer send.Close()
	done := make(chan error, 1)
	go func() { done <- send.SendText(ctx, bb.ID, "tsnet test") }()
	received, complete := false, false
	for !received || !complete {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			complete = true
		case ev := <-events:
			if ev.PeerID != aa.ID {
				t.Fatal("wrong sender")
			}
			if ev.Type == "offer" {
				if err := recv.Accept(ev.ID); err != nil {
					t.Fatal(err)
				}
			}
			if ev.Type == "received" && ev.Text == "tsnet test" {
				received = true
			}
		case <-ctx.Done():
			t.Fatal("timeout")
		}
	}
	send.Close()
	a.Close()
	cfg.AuthKeyFile = ""
	again, err := connect(ctx, cfg)
	if err != nil {
		t.Fatal("persistent reopen", err)
	}
	defer again.Close()
	state, err := again.Status(ctx)
	if err != nil || state.Self.ID != aa.ID {
		t.Fatal("lost node identity")
	}
}

// Exercise the actual C shared library over a private HTTPS control server.
// Only the test subprocess trusts the short-lived test CA.
func TestFullABI(t *testing.T) {
	lib := os.Getenv("TAILSHARE_TSNET_TEST_LIB")
	if lib == "" || os.Getenv("TAILSHARE_TSNET_ISOLATED") != "1" {
		t.Skip("requires isolated loopback namespace and full library")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("loopback only")
	}
	// A non-loopback interface prevents the production link monitor from
	// pausing while offline. No uplink, gateway or default route exists.
	for _, argv := range [][]string{{"link", "add", "tshare-fixture", "type", "dummy"}, {"addr", "add", "192.0.2.1/32", "dev", "tshare-fixture"}, {"link", "set", "tshare-fixture", "up"}} {
		if err := exec.Command("ip", argv...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	defer exec.Command("ip", "link", "del", "tshare-fixture").Run()
	testEnv(t)
	control := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.StartTLS()
	defer control.HTTPTestServer.Close()
	browser := &testcontrol.Server{RequireAuth: true, DERPMap: control.DERPMap, Logf: logger.Discard}
	browser.HTTPTestServer = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/") && browser.CompleteAuth(r.URL.Path) {
			w.WriteHeader(200)
			return
		}
		browser.ServeHTTP(w, r)
	}))
	browser.HTTPTestServer.StartTLS()
	defer browser.HTTPTestServer.Close()
	ca := filepath.Join(t.TempDir(), "control.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: control.HTTPTestServer.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-B", "-u", "abi_test.py", lib, control.HTTPTestServer.URL, browser.HTTPTestServer.URL)
	cmd.Env = append(os.Environ(), "SSL_CERT_FILE="+ca, "NO_PROXY=*", "no_proxy=*", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=")
	data, err := cmd.CombinedOutput()
	t.Log(string(data))
	if err != nil {
		t.Fatal(err)
	}
}
