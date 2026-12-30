//go:build linux && cgo

package typescript_test

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/transport/local"
)

// TestNative verifies the TypeScript caller and the actual shared library
// on a private Unix socket. The test binary never accesses a user profile.
func TestNative(t *testing.T) {
	node := os.Getenv("TAILSHARE_NODE")
	if node == "" {
		t.Skip("set TAILSHARE_NODE to the Node 24 executable")
	}
	dir, err := os.MkdirTemp("", "tsts")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	run := func(command string, args ...string) {
		t.Helper()
		cmd := exec.Command(command, args...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(output))
		}
	}
	so := filepath.Join(dir, "libipc.so")
	host := filepath.Join(dir, "test-host")
	run("go", "build", "-buildmode=c-shared", "-o", so, "..")
	run("cc", "-Wall", "-Werror", "-I..", "testdata/host.c", so, "-o", host)
	id := func(name string) tls.Certificate {
		c, err := ts.LoadIdentity(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	server, client := id("server"), id("client")
	s, err := daemon.New(daemon.Config{
		Engine: ts.Config{Certificate: id("network"), Pin: func(string) string { return "" },
			Dial:     func(context.Context, string) (net.Conn, error) { return nil, ts.ErrUntrusted },
			Identify: func(context.Context, net.Conn) (string, error) { return "", ts.ErrUntrusted }},
		IPC:   &daemon.Access{SessionInfo: true, Certificate: server, Clients: map[string]daemon.Role{ts.Fingerprint(client): daemon.Control}},
		Peers: map[string]string{"phone": "node"},
		Runtime: &daemon.Runtime{StartOffline: true, Drive: func(ctx context.Context, peer, handle string, current daemon.Settings) (daemon.Settings, error) {
			if daemon.ClientFingerprint(ctx) != ts.Fingerprint(client) || peer != "node" || handle != "share" || current.Drive {
				return current, ts.ErrRejected
			}
			current.Drive = true
			return current, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(dir, "socket")
	l, err := local.NewListener(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.ListenIPC(ctx, l) }()
	f, err := os.Open(filepath.Join(dir, "client"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, node, "testdata/native.ts", host, path, ts.Fingerprint(server))
	cmd.ExtraFiles = []*os.File{f}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	s.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
