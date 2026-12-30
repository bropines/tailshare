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

	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/transport/local"
)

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
	listen := func(_, _ string) (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }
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
	nonce := next("ready")["mcpSession"].(string)
	next("peers")
	send(`{"cmd":"mcp-enable"}`)
	if m := next("mcp"); m["enabled"] != false || m["error"] != "confirmation" {
		t.Fatal(m)
	}
	var previous string
	for _, end := range []string{"mcp-disable", "connect", "quit"} {
		send(`{"cmd":"mcp-enable","accepted":true,"value":"` + nonce + `"}`)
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
		c.SetDeadline(time.Now().Add(4 * time.Second))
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
		send(`{"cmd":"` + end + `"}`)
		if m := next("mcp"); m["enabled"] != false || m["error"] != "" || m["config"] != "" {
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
