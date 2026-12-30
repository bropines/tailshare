package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/agent"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/extensions"
	"github.com/bropines/tailshare/transport/local"
)

func TestStdioProcess(t *testing.T) {
	if flag.NArg() != 4 || flag.Arg(0) != "ts-test" {
		t.Skip("child only")
	}
	if run(flag.Arg(1), flag.Arg(2), flag.Arg(3)) != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestKeyPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if _, err := readKey(path); err == nil {
		t.Fatal("missing key accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created key")
	}
	if _, err := ts.LoadIdentity(path); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey(path); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(path, path+"link"); err != nil {
			t.Fatal(err)
		}
		if _, err := readKey(path + "link"); err == nil {
			t.Fatal("followed symlink")
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := readKey(path); err == nil {
			t.Fatal("public key file accepted")
		}
	}
}

func TestAuthenticatedStdio(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("unsupported transport")
	}
	dir, err := os.MkdirTemp("", "ts")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	endpoint := filepath.Join(dir, "s")
	if runtime.GOOS == "windows" {
		endpoint = filepath.Base(dir)
	}
	key := func(name string) tls.Certificate {
		c, err := ts.LoadIdentity(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	server, control, client := key("server"), key("control"), key("agent")
	principal := ts.Fingerprint(client)
	peerPin := ts.Fingerprint(key("peer"))
	reg := extensions.New(nil)
	budget, err := ts.PresetBudget("eco")
	if err != nil {
		t.Fatal(err)
	}
	if err = reg.Register(agent.Resources(budget)); err != nil {
		t.Fatal(err)
	}
	if err = reg.Grant(principal, "sdk.resources", 1, "resources.read"); err != nil {
		t.Fatal(err)
	}
	svc, err := daemon.New(daemon.Config{
		Engine: ts.Config{Certificate: key("wire"), Resources: budget, Pin: func(string) string { return peerPin },
			Dial:     func(context.Context, string) (net.Conn, error) { return nil, net.ErrClosed },
			Identify: func(context.Context, net.Conn) (string, error) { return "", net.ErrClosed }},
		Peers: map[string]string{"phone": "stable"},
		IPC:   &daemon.Access{Certificate: server, Clients: map[string]daemon.Role{principal: daemon.Agent, ts.Fingerprint(control): daemon.Control}, ServeAgent: agent.Serve(reg)}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	l, err := local.NewListener(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	joined := make(chan error, 1)
	go func() { joined <- svc.ListenIPC(ctx, l) }()
	defer func() { cancel(); <-joined }()
	connect := func() net.Conn {
		c, err := local.Dial(ctx, endpoint)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c, err := daemon.Authenticate(ctx, connect(), client, ts.Fingerprint(server)); err == nil {
		c.Close()
		t.Fatal("agent used control protocol")
	}
	if c, err := daemon.AuthenticateAgent(ctx, connect(), control, ts.Fingerprint(server)); err == nil {
		c.Close()
		t.Fatal("controller used agent protocol")
	}
	controller, err := daemon.Authenticate(ctx, connect(), control, ts.Fingerprint(server))
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestStdioProcess$", "--", "ts-test", endpoint, filepath.Join(dir, "agent"), ts.Fingerprint(server))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { input.Close(); cancel(); cmd.Wait() }()
	scan := bufio.NewScanner(output)
	exchange := func(request, expected string) {
		t.Helper()
		if _, err := fmt.Fprintln(input, request); err != nil {
			t.Fatal(err)
		}
		if !scan.Scan() || !json.Valid(scan.Bytes()) || !strings.Contains(scan.Text(), expected) {
			t.Fatalf("expected %q in %q (%v)", expected, scan.Text(), scan.Err())
		}
	}
	exchange(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, "serverInfo")
	fmt.Fprintln(input, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	exchange(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "sdk.resources_v1")
	exchange(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sdk.resources_v1","arguments":{}}}`, "BufferLimit")
	exchange(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"host.enqueue"}}`, "error")
	reg.Revoke(principal)
	exchange(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"sdk.resources_v1"}}`, "error")
	svc.Revoke(principal)
	if scan.Scan() || ctx.Err() != nil {
		t.Fatal("agent not disconnected")
	}
	controller.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err = io.WriteString(controller, `{"v":1,"id":1,"method":"resources"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(controller).ReadString('\n'); err != nil || !strings.Contains(line, `"ok"`) {
		t.Fatal(line, err)
	}
}
