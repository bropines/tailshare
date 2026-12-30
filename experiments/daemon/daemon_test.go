package integration

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/transport/local"
)

const quota = 7 << 20

// This test binary is re-executed as separate processes. The client receives
// the path to its private test identity, never the server or transfer key.
func TestClientProcess(t *testing.T) {
	args := flag.Args()
	if len(args) != 5 || args[0] != "tailshare-client" {
		t.Skip("subprocess only")
	}
	endpoint, key, serverPin, action := args[1], args[2], args[3], args[4]
	cert, err := ts.LoadIdentity(key)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	raw, err := local.Dial(ctx, endpoint)
	if err != nil {
		t.Fatal("transport", err)
	}
	defer raw.Close()
	secure, err := daemon.Authenticate(ctx, raw, cert, serverPin)
	if action == "deny" {
		if err == nil || secure != nil || ctx.Err() != nil {
			t.Fatalf("expected prompt authentication denial, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal("authentication", err)
	}
	defer secure.Close()
	if err := secure.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(secure, `{"v":1,"id":1,"method":"storage"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	var response struct {
		V, ID  int
		Code   string
		Result struct {
			Enabled       bool
			MaxInboxBytes int64
		}
	}
	if err := json.NewDecoder(secure).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.V != 1 || response.ID != 1 || response.Code != "ok" || !response.Result.Enabled || response.Result.MaxInboxBytes != quota {
		t.Fatalf("storage reply %+v", response)
	}
	if action == "hold" {
		fmt.Println("session-ready")
		var signal [1]byte
		if _, err := io.ReadFull(os.Stdin, signal[:]); err != nil {
			t.Fatal(err)
		}
	} else if action != "allow" {
		t.Fatal("unknown action")
	}
}

func TestLocalDaemon(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("unsupported local IPC")
	}
	dir, err := os.MkdirTemp("", "ts")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	endpoint := filepath.Join(dir, "s")
	if runtime.GOOS == "windows" {
		var salt [16]byte
		if _, err := rand.Read(salt[:]); err != nil {
			t.Fatal(err)
		}
		endpoint = fmt.Sprintf("integration-%x", salt)
	}
	identity := func(name string) tls.Certificate {
		t.Helper()
		key, err := ts.LoadIdentity(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	server, one, two := identity("server"), identity("one"), identity("two")
	identity("unknown")
	peerPin := ts.Fingerprint(identity("peer"))
	service, err := daemon.New(daemon.Config{
		Engine: ts.Config{
			Certificate: identity("transfer"),
			ReceiveDir:  filepath.Join(dir, "inbox"), MaxInboxBytes: quota,
			Pin:      func(string) string { return peerPin },
			Dial:     func(context.Context, string) (net.Conn, error) { return nil, net.ErrClosed },
			Identify: func(context.Context, net.Conn) (string, error) { return "", net.ErrClosed },
		},
		Peers: map[string]string{"fixture": "fixture-peer"},
		IPC:   &daemon.Access{Certificate: server, Clients: map[string]daemon.Role{ts.Fingerprint(one): daemon.Control, ts.Fingerprint(two): daemon.Control}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	l, err := local.NewListener(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- service.ListenIPC(ctx, l) }()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client := func(key, action string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestClientProcess$", "-test.timeout=15s", "--", "tailshare-client", endpoint, filepath.Join(dir, key), ts.Fingerprint(server), action)
		cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
		return cmd
	}
	run := func(key, action string) {
		t.Helper()
		if out, err := client(key, action).CombinedOutput(); err != nil {
			t.Fatalf("client %s %s: %v\n%s", key, action, err, out)
		}
	}
	run("unknown", "deny")
	holder := client("one", "hold")
	input, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	holder.Stderr = &stderr
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		input.Close()
		if holder.ProcessState == nil {
			_ = holder.Wait()
		}
	}()
	ready, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || ready != "session-ready\n" {
		input.Close()
		_ = holder.Wait()
		t.Fatalf("first client: %v %q %s", err, ready, stderr.String())
	}
	run("two", "deny")
	if _, err := input.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	input.Close()
	if err := holder.Wait(); err != nil {
		t.Fatal("client exit", err, stderr.String())
	}
	run("two", "allow")
	service.Revoke(ts.Fingerprint(two))
	run("two", "deny")
	run("one", "allow")
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("listener shutdown", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("listener shutdown stalled")
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Lstat(endpoint); !os.IsNotExist(err) {
			t.Fatal("socket survived shutdown", err)
		}
	}
}
