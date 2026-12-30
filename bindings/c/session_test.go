//go:build cgo && (linux || darwin || windows)

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/transport/local"
)

type fixture struct {
	addr, pin string
	pem       []byte
}

func setup(t *testing.T) fixture {
	t.Helper()
	dir, err := os.MkdirTemp("", "tsi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	makeID := func(name string) tls.Certificate {
		c, err := ts.LoadIdentity(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	engine, server, client := makeID("engine"), makeID("server"), makeID("client")
	pem, err := os.ReadFile(filepath.Join(dir, "client"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ipc")
	if runtime.GOOS == "windows" {
		path = filepath.Base(dir)
	}
	l, err := local.NewListener(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := daemon.New(daemon.Config{
		Engine: ts.Config{
			Certificate: engine,
			Pin:         func(string) string { return "" },
			Dial:        func(context.Context, string) (net.Conn, error) { return nil, ts.ErrUntrusted },
			Identify:    func(context.Context, net.Conn) (string, error) { return "", ts.ErrUntrusted },
			Resources:   &ts.ResourceBudget{},
		},
		Peers:     map[string]string{"phone": "peer"},
		IPC:       &daemon.Access{Certificate: server, Clients: map[string]daemon.Role{ts.Fingerprint(client): daemon.Observe}},
		OutboxDir: filepath.Join(dir, "queue"), Quota: 1000,
		Open: func(context.Context, string, string) (*os.File, string, error) {
			t.Error("observer received control")
			return nil, "", ts.ErrRejected
		},
	})
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() { defer wg.Done(); _ = s.ServeIPC(context.Background(), c) }()
		}
	}()
	t.Cleanup(func() { l.Close(); s.Close(); wg.Wait() })
	return fixture{path, ts.Fingerprint(server), pem}
}

func connect(t *testing.T, f fixture) (uint64, *session) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	id, status := openSession(ctx, f.addr, f.pem, f.pin)
	if status != ok {
		t.Fatal(status)
	}
	t.Cleanup(func() { closeSession(id) })
	return id, lookup(id)
}

func TestAdmission(t *testing.T) {
	f := setup(t)
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	path := filepath.Join(t.TempDir(), "unknown")
	if _, err := ts.LoadIdentity(path); err != nil {
		t.Fatal(err)
	}
	unknown, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if id, s := openSession(ctx, f.addr, unknown, f.pin); id != 0 || s != auth {
		t.Fatal("unapproved identity admitted", s)
	}
	for _, bad := range []fixture{{f.addr, f.pin, nil}, {f.addr, f.pin, []byte("bad")}, {f.addr, strings.Repeat("0", 64), f.pem}, {"https://example.invalid", f.pin, f.pem}} {
		if id, s := openSession(ctx, bad.addr, bad.pem, bad.pin); id != 0 || s == ok {
			t.Fatal("unexpected access")
		}
	}
	_, s := connect(t, f)
	for _, raw := range []string{
		`{"method":"storage","id":9}`, `{"method":"storage","method":"storage"}`,
		`{"method":"host.enqueue","peer":"phone","handle":"/etc/passwd"}`,
		`{"method":"host.open","peer":"phone","handle":"abc"}`,
		`{"method":"storage"}` + "\n" + `{"method":"jobs.snapshot"}`, `{"method":"cancel","target":8}`,
	} {
		if _, rc := s.call(ctx, []byte(raw)); rc != invalid {
			t.Fatal(raw, rc)
		}
	}
	raw, rc := s.call(ctx, []byte(`{"method":"host.enqueue","peer":"phone","handle":"picker"}`))
	if rc != ok || !bytes.Contains(raw, []byte(`"code":"untrusted"`)) {
		t.Fatal(rc, string(raw))
	}
}

func TestParallelAndLateReplies(t *testing.T) {
	id, s := connect(t, setup(t))
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	watch := []byte(`{"method":"jobs.watch","revision":0}`)
	waiting := make(chan int, 1)
	begin := func(target uint64) {
		go func() { _, rc := s.call(ctx, watch); waiting <- rc }()
		for {
			s.mu.Lock()
			found := s.pending[target] != nil
			s.mu.Unlock()
			if found {
				return
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(time.Millisecond)
		}
	}
	begin(1)
	raw, rc := s.call(ctx, []byte(`{"method":"storage"}`))
	if rc != ok || !bytes.Contains(raw, []byte(`"id":2`)) {
		t.Fatal(rc, string(raw))
	}
	raw, rc = s.call(ctx, []byte(`{"method":"cancel","target":1}`))
	if rc != ok || !bytes.Contains(raw, []byte(`"requested":true`)) || <-waiting != ok {
		t.Fatal(rc, string(raw))
	}
	limited, stop := context.WithTimeout(ctx, 80*time.Millisecond)
	defer stop()
	if _, rc = s.call(limited, watch); rc != timeout {
		t.Fatal("watch", rc)
	}
	if _, rc = s.call(ctx, []byte(`{"method":"cancel","target":4}`)); rc != ok {
		t.Fatal(rc)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				raw, rc := s.call(ctx, []byte(`{"method":"resources"}`))
				if rc != ok || !json.Valid(raw) || !bytes.Contains(raw, []byte(`"BufferLimit"`)) {
					t.Error(rc, string(raw))
				}
			}
		}()
	}
	wg.Wait()
	begin(46)
	if closeSession(id) != ok || closeSession(id) != closed || lookup(id) != nil || <-waiting != closed {
		t.Fatal("close did not interrupt watch")
	}
}

func TestCExample(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("Linux c-shared integration")
	}
	dir := t.TempDir()
	build := func(name string, args ...string) {
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	build("go", "build", "-buildmode=c-shared", "-o", filepath.Join(dir, "libtailshare.so"), ".")
	exe := filepath.Join(dir, "storage")
	build("cc", "-Wall", "-Wextra", "-Werror", "-I.", "example/storage.c", "-L"+dir, "-Wl,-rpath,"+dir, "-ltailshare", "-o", exe)
	f := setup(t)
	cmd := exec.Command(exe, f.addr, f.pin)
	cmd.Stdin = bytes.NewReader(f.pem)
	out, err := cmd.CombinedOutput()
	if err != nil || !json.Valid(out) || !bytes.Contains(out, []byte(`"code":"ok"`)) {
		t.Fatal(err, string(out))
	}
}

func TestBundledCClient(t *testing.T) {
	if os.Getenv("TAILSHARE_TEST_BUNDLED_CLIENT") != "1" {
		t.Skip("requires local build next to the test executable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := "storage"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	f := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(self), name), f.addr, f.pin)
	cmd.Stdin = bytes.NewReader(f.pem)
	out, err := cmd.CombinedOutput()
	if err != nil || !json.Valid(out) || !bytes.Contains(out, []byte(`"code":"ok"`)) {
		t.Fatal(err, string(out))
	}
}

func TestSessionExtensions(t *testing.T) {
	const op = `"operation":"0123456789abcdef0123456789abcdef"`
	for _, raw := range []string{
		`{"method":"session.info"}`,
		`{"method":"host.enqueue","peer":"a","handle":"s",` + op + `}`,
	} {
		if _, ok := parameters([]byte(raw)); !ok {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{
		`{"method":"session.info","handle":"s"}`,
		`{"method":"host.cancel","peer":"a","handle":"s",` + op + `}`,
		`{"method":"host.enqueue","peer":"a","handle":"s","operation":"bad"}`,
		`{"method":"host.enqueue","peer":"a","handle":"s",` + op + `,` + op + `}`,
	} {
		if _, ok := parameters([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
}

func TestRuntimeParameters(t *testing.T) {
	const epoch = `"epoch":"0123456789abcdef0123456789abcdef"`
	for _, raw := range []string{
		`{"method":"state.snapshot"}`,
		`{"method":"state.snapshot",` + epoch + `,"offset":6,"revision":0}`,
		`{"method":"state.watch",` + epoch + `,"revision":0}`,
		`{"method":"host.drive","peer":"a","handle":"s"}`,
		`{"method":"host.transport","peer":"a","handle":"s"}`,
		`{"method":"host.limits","peer":"a","handle":"s"}`,
	} {
		if _, ok := parameters([]byte(raw)); !ok {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{
		`{"method":"state.snapshot","offset":6,"revision":0}`,
		`{"method":"state.watch","epoch":"x","revision":0}`,
		`{"method":"state.watch",` + epoch + `,` + epoch + `,"revision":0}`,
		`{"method":"state.watch",` + epoch + `,"revision":0,"offset":6}`,
		`{"method":"host.drive","peer":"a","handle":"s",` + epoch + `}`,
	} {
		if _, ok := parameters([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
}
