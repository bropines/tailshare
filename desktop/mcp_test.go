package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/transport/local"
)

type mcpTestListener struct{ net.Listener }

func (l mcpTestListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return inbound{c, "100.64.0.11:50000"}, nil
}
func TestDesktopMCP(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME", "APPDATA"} {
		t.Setenv(key, dir)
	}
	_, api := testNetwork(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	input, commands := io.Pipe()
	messages, output := io.Pipe()
	defer messages.Close()
	defer commands.Close()
	address := make(chan string, 2)
	listen := func(_, _ string) (net.Listener, error) {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		address <- l.Addr().String()
		return mcpTestListener{l}, nil
	}
	done := make(chan error, 1)
	go func() { done <- serveUI(ctx, api, input, output, listen); input.Close(); output.Close() }()
	stop := context.AfterFunc(ctx, func() { messages.Close(); commands.Close() })
	defer stop()
	send := func(line string) {
		t.Helper()
		if _, err := fmt.Fprintln(commands, line); err != nil {
			t.Fatal(err)
		}
	}
	dec := json.NewDecoder(messages)
	next := func(kind string) uiMsg {
		t.Helper()
		for {
			var m uiMsg
			if err := dec.Decode(&m); err != nil {
				t.Fatal(err)
			}
			if m["type"] == "error" {
				t.Fatal(m)
			}
			if m["type"] == kind {
				return m
			}
		}
	}
	next("interfaces")
	send(`{"cmd":"mcp-status"}`)
	if next("mcp")["enabled"] != false {
		t.Fatal("enabled by default")
	}
	send(`{"cmd":"connect"}`)
	ready := next("ready")
	nonce := ready["mcpSession"].(string)
	addr := <-address
	certB, err := ts.LoadIdentity(filepath.Join(dir, "phone.pem"))
	if err != nil {
		t.Fatal(err)
	}
	phone, err := ts.New(ts.Config{Certificate: certB, ReceiveDir: filepath.Join(dir, "inbox"), Pin: func(string) string { return ready["fp"].(string) }, Identify: func(context.Context, net.Conn) (string, error) { return "self", nil }, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
	}, Event: func(ts.Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer phone.Close()
	next("peers")
	send(`{"cmd":"mcp-enable"}`)
	if m := next("mcp"); m["enabled"] != false || m["error"] != "confirmation" {
		t.Fatal(m)
	}
	send(`{"cmd":"pin","id":"phone","fp":"` + ts.Fingerprint(certB) + `"}`)
	next("peers")
	var previous string
	for _, end := range []string{"mcp-disable", "connect", "quit"} {
		extra := ""
		if end == "connect" {
			extra = `,"options":{"receive":"1","send":"1","manage":"1"}`
		}
		send(`{"cmd":"mcp-enable","accepted":true,"value":"` + nonce + `"` + extra + `}`)
		m := next("mcp")
		if m["enabled"] != true {
			t.Fatal(m)
		}
		var cfg struct {
			MCPServers map[string]struct {
				Command string
				Args    []string
			}
		}
		raw := m["config"].(string)
		if raw == previous || strings.Contains(raw, "PRIVATE KEY") || json.Unmarshal([]byte(raw), &cfg) != nil {
			t.Fatal("invalid configuration")
		}
		previous = raw
		command := cfg.MCPServers["tailshare"]
		if len(command.Args) != 6 || !filepath.IsAbs(command.Command) {
			t.Fatal("invalid proxy command")
		}
		endpoint, key, pin := command.Args[1], command.Args[3], command.Args[5]
		cert, err := tls.LoadX509KeyPair(key, key)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := local.Dial(ctx, endpoint)
		if err != nil {
			t.Fatal(err)
		}
		c, err := daemon.AuthenticateAgent(ctx, conn, cert, pin)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(9 * time.Second))
		reader := bufio.NewReader(c)
		check := func(line, want string) {
			t.Helper()
			if _, err := fmt.Fprintln(c, line); err != nil {
				t.Fatal(err)
			}
			result, err := reader.ReadString('\n')
			if err != nil || !strings.Contains(result, want) || strings.Contains(result, "phone") || strings.Contains(result, "send.text") || strings.Contains(result, "drive.") {
				t.Fatal(result, err)
			}
		}
		check(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, "serverInfo")
		fmt.Fprintln(c, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		check(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "sdk.activity_v1")
		check(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sdk.activity_v1"}}`, "uploadBlocks")
		check(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"send.text.phone_v1"}}`, "error")
		if end == "connect" {
			id := 4
			call := func(tool, args string) {
				t.Helper()
				id++
				fmt.Fprintf(c, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"transfer.%s_v1","arguments":%s}}`+"\n", id, tool, args)
			}
			read := func(want string) {
				t.Helper()
				line, err := reader.ReadString('\n')
				if err != nil || !strings.Contains(line, want) || strings.Contains(line, "secret") {
					t.Fatalf("expected %s, got %s (%v)", want, line, err)
				}
			}
			call("peers", "{}")
			read("phone")
			call("file", `{"peer":"phone","path":"/etc/passwd"}`)
			read("isError")
			call("link", `{"peer":"phone","url":"file:///tmp/no"}`)
			read("error")
			var previousID string
			for _, action := range []string{"reject", "accept"} {
				delivered := make(chan error, 1)
				go func() { delivered <- phone.SendText(ctx, "self", "secret") }()
				offer := next("offer")
				call("offers", "{}")
				read(offer["id"].(string))
				call(action, `{"id":"`+offer["id"].(string)+`"}`)
				prompt := next("mcp-confirm")
				if prompt["fp"] != ts.Fingerprint(certB) || prompt["action"] != action || prompt["id"] == previousID {
					t.Fatal(prompt)
				}
				if previousID != "" {
					send(`{"cmd":"mcp-decision","id":"` + previousID + `","accepted":false}`)
				}
				previousID = prompt["id"].(string)
				send(`{"cmd":"mcp-decision","id":"` + previousID + `","accepted":true}`)
				if action == "accept" {
					if got := next("received"); got["value"] != "secret" {
						t.Fatal(got)
					}
				} else {
					next("cancelled")
				}
				read("applied")
				if err := <-delivered; (err == nil) != (action == "accept") {
					t.Fatal(action, err)
				}
			}
			call("text", `{"peer":"phone","text":"exact content"}`)
			prompt := next("mcp-confirm")
			if prompt["value"] != "exact content" {
				t.Fatal(prompt)
			}
			send(`{"cmd":"mcp-decision","id":"` + prompt["id"].(string) + `","accepted":false}`)
			read("error")
			call("file", `{"peer":"phone"}`)
			if next("mcp-confirm")["action"] != "file" {
				t.Fatal("missing picker")
			}
			// Disconnect with the native file chooser still open.
		} else {
			check(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"transfer.peers_v1"}}`, "error")
		}
		send(`{"cmd":"` + end + `"}`)
		disabled := next("mcp")
		if end == "mcp-disable" {
			old := nonce
			nonce = disabled["mcpSession"].(string)
			send(`{"cmd":"mcp-enable","accepted":true,"value":"` + old + `"}`)
			if next("mcp")["error"] != "confirmation" {
				t.Fatal("enable token reused")
			}
		}
		if m := disabled; m["enabled"] != false || m["error"] != "" || m["config"] != "" {
			t.Fatal(m)
		}
		if _, err := os.Lstat(filepath.Dir(key)); !os.IsNotExist(err) {
			t.Fatal("key directory survived", end, err)
		}
		if _, err := reader.ReadByte(); err == nil || os.IsTimeout(err) {
			t.Fatal("live session after " + end)
		}
		c.Close()
		if end == "connect" {
			old := nonce
			nonce = next("ready")["mcpSession"].(string)
			next("peers")
			send(`{"cmd":"mcp-enable","accepted":true,"value":"` + old + `"}`)
			if m := next("mcp"); m["enabled"] != false || m["error"] != "confirmation" {
				t.Fatal("stale confirmation", m)
			}
		}
	}
	next("disconnected")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
