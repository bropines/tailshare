// Built with either legacy.go or current.go and exactly one SDK checkout.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	ts "github.com/bropines/tailshare"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	args := os.Args[1:]
	role, dir := args[0], args[1]
	cert, err := ts.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return err
	}
	if role == "identity" {
		fmt.Println(ts.Fingerprint(cert))
		return nil
	}
	mode, pin := args[2], args[3]
	events := make(chan ts.Event, 32)
	ack := make(chan struct{}, 1)
	var routes, hashing atomic.Int64
	cfg := ts.Config{
		Certificate: cert,
		ReceiveDir:  filepath.Join(dir, "inbox"),
		Pin: func(peer string) string {
			if peer == "fixture" {
				return pin
			}
			return ""
		},
		Dial: func(ctx context.Context, peer string) (net.Conn, error) {
			if role != "send" || peer != "fixture" {
				return nil, net.ErrClosed
			}
			host, _, err := net.SplitHostPort(args[4])
			if err != nil || host != "127.0.0.1" {
				return nil, net.ErrClosed
			}
			return new(net.Dialer).DialContext(ctx, "tcp4", args[4])
		},
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			addr, ok := c.RemoteAddr().(*net.TCPAddr)
			if ok && addr.IP.IsLoopback() {
				return "fixture", nil
			}
			return "", net.ErrClosed
		},
		ValidateReuse: func(ctx context.Context, _ string, _ net.Conn) error { return ctx.Err() },
		OnRoute: func(_ string, _ net.Conn, outgoing bool) {
			if outgoing {
				routes.Add(1)
			}
		},
		Event: func(ev ts.Event) {
			track(ev)
			if ev.Outgoing {
				if ev.Type == "hashing" {
					hashing.Add(1)
				}
				return
			}
			if ev.Type != "progress" {
				events <- ev
			}
		},
		OnDelivered: func(string) {
			select {
			case ack <- struct{}{}:
			default:
			}
		},
	}
	configure(&cfg, mode)
	engine, err := ts.New(cfg)
	if err != nil {
		return err
	}
	defer engine.Close()
	if role == "send" {
		if err := engine.SendFile(ctx, "fixture", args[5], "payload.bin", "application/octet-stream"); err != nil {
			return err
		}
		fmt.Println(hashing.Load(), routes.Load(), blockSize())
		return nil
	}
	if role != "receive" {
		return fmt.Errorf("unknown role")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- engine.Serve(ln) }()
	fmt.Println(ln.Addr().String(), ts.Fingerprint(cert))
	var accepted string
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			return fmt.Errorf("server exited early: %v", err)
		case ev := <-events:
			if ev.Kind != "file" || ev.PeerID != "fixture" || ev.Name != "payload.bin" || ev.ID == "" {
				return fmt.Errorf("unexpected event: %q", ev.Type)
			}
			switch ev.Type {
			case "offer":
				if accepted != "" {
					return fmt.Errorf("duplicate consent")
				}
				accepted = ev.ID
				if err := engine.Accept(ev.ID); err != nil {
					return err
				}
			case "received":
				if accepted != ev.ID || ev.Total != ev.Done || ev.Path == "" {
					return fmt.Errorf("incomplete delivery")
				}
				select {
				case <-ack:
				case <-ctx.Done():
					return ctx.Err()
				}
				if len(events) != 0 {
					return fmt.Errorf("unexpected terminal events")
				}
				return os.Rename(ev.Path, filepath.Join(dir, "result.bin"))
			default:
				return fmt.Errorf("unexpected receiver state: %q", ev.Type)
			}
		}
	}
}
