// Example starts an isolated read-only TailShare MCP endpoint. It never
// opens the user's profile, accepts device traffic or creates persistent ACLs.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/agent"
	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/extensions"
	"github.com/bropines/tailshare/transport/local"
)

func main() {
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: example ABSOLUTE_PATH_TO_TAILSHARE_MCP")
		os.Exit(2)
	}
	if err := demo(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func demo(binary string) error {
	dir, err := os.MkdirTemp("", "ts-mcp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	endpoint := filepath.Join(dir, "s")
	if runtime.GOOS == "windows" {
		endpoint = filepath.Base(dir)
	}
	key := filepath.Join(dir, "agent.pem")
	client, err := ts.LoadIdentity(key)
	if err != nil {
		return err
	}
	server, err := ts.LoadIdentity(filepath.Join(dir, "local.pem"))
	if err != nil {
		return err
	}
	wire, err := ts.LoadIdentity(filepath.Join(dir, "transfer.pem"))
	if err != nil {
		return err
	}
	budget, err := ts.PresetBudget("eco")
	if err != nil {
		return err
	}
	reg := extensions.New(nil)
	if err = reg.Register(agent.Resources(budget)); err != nil {
		return err
	}
	pin := ts.Fingerprint(client)
	acl := fmt.Sprintf(`{"version":1,"default":"deny","grants":[{"principal":"%s","id":"sdk.resources","version":1,"permission":"resources.read"}]}`, pin)
	if err = reg.LoadACL([]byte(acl)); err != nil {
		return err
	}
	s, err := daemon.New(daemon.Config{
		Engine: ts.Config{Certificate: wire, Resources: budget, Pin: func(string) string { return "" },
			Dial:     func(context.Context, string) (net.Conn, error) { return nil, net.ErrClosed },
			Identify: func(context.Context, net.Conn) (string, error) { return "", net.ErrClosed }},
		Peers: map[string]string{"disabled": "no-network"},
		IPC:   &daemon.Access{Certificate: server, Clients: map[string]daemon.Role{pin: daemon.Agent}, ServeAgent: agent.Serve(reg)},
	})
	if err != nil {
		return err
	}
	defer s.Close()
	l, err := local.NewListener(endpoint)
	if err != nil {
		return err
	}
	defer l.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	settings := map[string]any{"mcpServers": map[string]any{"tailshare": map[string]any{"command": binary, "args": []string{"--endpoint", endpoint, "--identity", key, "--server-pin", ts.Fingerprint(server)}}}}
	if err = json.NewEncoder(os.Stdout).Encode(settings); err != nil {
		return err
	}
	err = s.ListenIPC(ctx, l)
	if ctx.Err() != nil {
		return nil
	}
	return err
}
