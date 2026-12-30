package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/agent"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/extensions"
	"github.com/bropines/tailshare/transport/local"
)

type mcpSession struct {
	controls   *controls
	config     string
	stop       context.CancelFunc
	done       chan struct{}
	cleanupErr error
}

func (m *mcpSession) status(code string) uiMsg {
	var options map[string]string
	config := ""
	if m != nil {
		config = m.config
		options = m.controls.options
	}
	return uiMsg{"type": "mcp", "options": options, "enabled": m != nil, "config": config, "error": code}
}

// The native host alone may request this. No network/transfer identity is
// used for local applications. Every launch has a new socket and key pair.
func startMCP(s *guiSession, options map[string]string, peers []guiPeer) (*mcpSession, error) {
	if s == nil || s.engine == nil || s.ctx.Err() != nil {
		return nil, ts.ErrClosed
	}
	dir, err := os.MkdirTemp(storageRoot, "ts-mcp-")
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			os.RemoveAll(dir)
		}
	}()
	if err = secureMCPDir(dir); err != nil {
		return nil, err
	}
	serverPath := filepath.Join(dir, "server.pem")
	server, err := ts.LoadIdentity(serverPath)
	if err != nil {
		return nil, err
	}
	if err = os.Remove(serverPath); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "agent.pem")
	client, err := ts.LoadIdentity(path)
	if err != nil {
		return nil, err
	}
	pin := ts.Fingerprint(client)
	b := newControls(s, options, peers)
	reg := extensions.New(b.consent)
	if err = b.register(reg, pin); err != nil {
		return nil, err
	}
	if err = reg.Register(agent.Activity(s.engine)); err != nil {
		return nil, err
	}
	if err = reg.Grant(pin, "sdk.activity", 1, "activity.read"); err != nil {
		return nil, err
	}
	endpoint := filepath.Join(dir, "s")
	binary := "tailshare-mcp"
	if runtime.GOOS == "windows" {
		endpoint = filepath.Base(dir)
		binary += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		// Resolve only the adjacent binary. Never search the current directory.
		binary = filepath.Join(filepath.Dir(exe), binary)
	} else {
		return nil, err
	}
	settings, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"tailshare": map[string]any{"command": binary, "args": []string{"--endpoint", endpoint, "--identity", path, "--server-pin", ts.Fingerprint(server)}}}})
	if err != nil {
		return nil, err
	}
	listener, err := local.NewListener(endpoint)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	m := &mcpSession{controls: b, config: string(settings), stop: cancel, done: make(chan struct{})}
	ready = true
	go func(l net.Listener) {
		defer close(m.done)
		defer cancel()
		_ = daemon.ListenAgent(ctx, l, server, pin, agent.Serve(reg))
		reg.Revoke(pin)
		m.cleanupErr = os.RemoveAll(dir)
	}(listener)
	return m, nil
}
