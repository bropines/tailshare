// SPDX-License-Identifier: BSD-3-Clause

// tailshare-tsnet is the autonomous, optional Tailscale transport CLI.
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
	overlay "github.com/bropines/tailshare/transport/tsnet"
	"golang.org/x/term"
)

type options struct {
	profile, id, pin, path string
	port                   int
	quota                  int64
	network                overlay.Config
}

func parse(args []string) (string, options, error) {
	var o options
	if len(args) == 0 {
		return "", o, flag.ErrHelp
	}
	op := args[0]
	f := flag.NewFlagSet("tailshare-tsnet "+op, flag.ContinueOnError)
	f.SetOutput(io.Discard) // don't echo a mistaken credential or a path
	f.StringVar(&o.profile, "profile", "", "private absolute profile path")
	f.StringVar(&o.network.Hostname, "hostname", "", "Tailscale device name")
	f.StringVar(&o.network.AuthKeyFile, "auth-key-file", "", "<profile>/tsnet.auth")
	f.BoolVar(&o.network.Ephemeral, "ephemeral", false, "use in-memory Tailscale identity")
	f.StringVar(&o.network.ControlURL, "control-url", "", "approved HTTPS control origin")
	f.BoolVar(&o.network.AllowCustomControl, "allow-custom-control", false, "approve custom control")
	f.StringVar(&o.id, "peer", "", "stable Tailscale node ID")
	f.StringVar(&o.pin, "pin", "", "trusted peer certificate SHA-256")
	f.IntVar(&o.port, "port", 28116, "TCP port")
	f.Int64Var(&o.quota, "quota", 8<<30, "receive byte limit")
	f.StringVar(&o.path, "file", "", "absolute path of file to send")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !filepath.IsAbs(o.profile) || filepath.Clean(o.profile) != o.profile || o.port < 1 || o.port > 65535 || o.quota <= 0 {
		return "", o, flag.ErrHelp
	}
	o.network.Dir = filepath.Join(o.profile, "tsnet")
	if o.network.AuthKeyFile != "" && o.network.AuthKeyFile != filepath.Join(o.profile, "tsnet.auth") {
		return "", o, flag.ErrHelp
	}
	if (op == "send") != (o.path != "") {
		return "", o, flag.ErrHelp
	}
	switch op {
	case "login", "status", "peers":
		if o.network.Ephemeral && op == "login" {
			return "", o, flag.ErrHelp
		}
	case "send", "receive":
		if _, err := hex.DecodeString(o.pin); err != nil || len(o.pin) != 64 || strings.ToLower(o.pin) != o.pin || o.id == "" || len(o.id) > 128 || (op == "send" && !filepath.IsAbs(o.path)) {
			return "", o, flag.ErrHelp
		}
	default:
		return "", o, flag.ErrHelp
	}
	return op, o, nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	err := run(ctx, os.Args[1:])
	if err == nil {
		return
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintln(os.Stderr, "tailshare-tsnet login|status|peers|send|receive --profile ABS [--hostname NAME] [--auth-key-file ABS/tsnet.auth] [--control-url HTTPS_ORIGIN --allow-custom-control] [--ephemeral] [--peer NODE_ID --pin SHA256] [--file ABS] [--port N] [--quota BYTES]")
	case errors.Is(err, overlay.ErrConfig):
		fmt.Fprintln(os.Stderr, "unsafe profile or invalid node configuration (build with -tags ts_omit_logtail)")
	case errors.Is(err, overlay.ErrConnect):
		fmt.Fprintln(os.Stderr, "could not start Tailscale node")
	default:
		fmt.Fprintln(os.Stderr, "TailShare:", ts.ErrorCode(err))
	}
	os.Exit(1)
}

func run(ctx context.Context, args []string) error {
	op, o, err := parse(args)
	if err != nil {
		return err
	}
	if overlay.PrivateDir(o.profile) != nil {
		return overlay.ErrConfig
	}
	cert, err := overlay.Identity(o.profile)
	if err != nil {
		return err
	}
	if op == "login" && o.network.AuthKeyFile == "" {
		if !term.IsTerminal(int(os.Stderr.Fd())) {
			return overlay.ErrConfig
		}
		o.network.LoginURL = func(url string) { fmt.Fprintln(os.Stderr, "Open this private URL to enroll the node:", url) }
	}
	setup, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	node, err := overlay.Open(setup, o.network)
	if err != nil {
		return err
	}
	defer node.Close()
	status, err := node.Status(setup)
	if err != nil {
		return err
	}
	stop()
	own := ts.Fingerprint(cert)
	encoder := json.NewEncoder(os.Stdout)
	switch op {
	case "login", "status":
		return encoder.Encode(map[string]any{"self": status.Self, "pin": own})
	case "peers":
		return encoder.Encode(status.Peers)
	}
	if o.id == status.Self.ID || o.pin == own {
		return ts.ErrUntrusted
	}
	dest := netip.AddrPort{}
	for _, p := range status.Peers {
		if p.ID == o.id && len(p.IPs) > 0 {
			dest = netip.AddrPortFrom(p.IPs[0], uint16(o.port))
		}
	}
	if !dest.IsValid() || len(status.Self.IPs) == 0 {
		return ts.ErrUntrusted
	}
	inbox := filepath.Join(o.profile, "inbox")
	if overlay.PrivateDir(inbox) != nil {
		return overlay.ErrConfig
	}
	sending := op == "send"
	// This one-shot CLI permits one specified direction + peer + file. Keep
	// progress off the channel, so a slow prompt cannot block core callbacks.
	events := make(chan ts.Event, 16)
	engine, err := ts.New(ts.Config{
		Certificate: cert, ReceiveDir: inbox, MaxInboxBytes: o.quota, MaxStreams: 4,
		Pin: func(id string) string {
			if id == o.id {
				return o.pin
			}
			return ""
		},
		Identify: node.Identify,
		Authorize: func(a ts.AccessRequest) bool {
			return a.PeerID == o.id && a.Pin == o.pin && a.Outgoing == sending && (a.Kind == "image" || a.Kind == "file")
		},
		Dial: func(ctx context.Context, id string) (net.Conn, error) {
			if !sending || id != o.id {
				return nil, ts.ErrUntrusted
			}
			return node.Dial(ctx, id, dest.String())
		},
		ValidateReuse: func(ctx context.Context, id string, c net.Conn) error {
			owner, err := node.Identify(ctx, c)
			if err != nil || owner != id || id != o.id {
				return ts.ErrUntrusted
			}
			return nil
		},
		Event: func(e ts.Event) {
			if sending || e.Outgoing || e.Type == "progress" {
				return
			}
			select {
			case events <- e:
			default:
			}
		},
	})
	if err != nil {
		return err
	}
	defer engine.Close()
	if sending {
		f, err := node.OpenSource(o.path, o.profile)
		if err != nil {
			return err
		}
		defer f.Close()
		return engine.SendOpenFile(ctx, o.id, f, filepath.Base(o.path), "application/octet-stream")
	}
	l, err := node.Listen(netip.AddrPortFrom(status.Self.IPs[0], uint16(o.port)).String())
	if err != nil {
		return err
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() { done <- engine.Serve(l) }()
	fmt.Fprintln(os.Stderr, "Waiting for one file")
	return receive(ctx, engine, events, done, o.id)
}

func receive(ctx context.Context, e *ts.Engine, events <-chan ts.Event, done <-chan error, peer string) error {
	var active string
	var answer <-chan bool
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			if err == nil {
				return io.EOF
			}
			return err
		case yes := <-answer:
			answer = nil
			if !yes {
				_ = e.Reject(active)
				return ts.ErrOffer
			}
			if err := e.Accept(active); err != nil {
				return err
			}
		case v := <-events:
			if v.Type == "offer" {
				if active != "" || v.PeerID != peer {
					_ = e.Reject(v.ID)
					continue
				}
				active = v.ID
				fmt.Fprintf(os.Stderr, "Receive %q (%d bytes) from %q? Type yes to accept: ", v.Name, v.Total, peer)
				reply := make(chan bool, 1)
				answer = reply
				go func() {
					line, err := bufio.NewReader(io.LimitReader(os.Stdin, 16)).ReadString('\n')
					reply <- err == nil && strings.TrimSpace(line) == "yes"
				}()
			} else if active != "" && v.ID == active {
				if v.Type == "received" {
					// Let the sender query the completion receipt before this one-shot
					// service closes its listener and overlay.
					select {
					case <-ctx.Done():
					case <-time.After(3 * time.Second):
					}
					return json.NewEncoder(os.Stdout).Encode(map[string]string{"received": v.Path})
				}
				if v.Type != "accepted" {
					return ts.ErrFile
				}
			}
		}
	}
}
