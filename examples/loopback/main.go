// Command loopback exchanges one text message between two temporary SDK
// instances. All traffic stays on this machine.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bropines/tailshare"
)

func main() {
	if err := demo(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Each test endpoint has exactly one possible peer. Its certificate is
// pinned before the first request. A real host resolves IDs using its
// authenticated network and stores pins only after the user checks them.
func endpoint(cert tls.Certificate, peer string, remote tls.Certificate, addr string, event func(tailshare.Event)) (*tailshare.Engine, error) {
	return tailshare.New(tailshare.Config{
		Certificate: cert,
		Pin: func(id string) string {
			if id != peer {
				return ""
			}
			return tailshare.Fingerprint(remote)
		},
		Dial: func(ctx context.Context, id string) (net.Conn, error) {
			if id != peer || addr == "" {
				return nil, tailshare.ErrUntrusted
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
		},
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			if addr != "" || !c.RemoteAddr().(*net.TCPAddr).IP.IsLoopback() {
				return "", tailshare.ErrUntrusted
			}
			// Only the pinned sender can complete mutual TLS.
			return peer, nil
		},
		Event: event,
	})
}

func demo(in io.Reader, out io.Writer) error {
	dir, err := os.MkdirTemp("", "tailshare-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	alice, err := tailshare.LoadIdentity(filepath.Join(dir, "alice.pem"))
	if err != nil {
		return err
	}
	bob, err := tailshare.LoadIdentity(filepath.Join(dir, "bob.pem"))
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Keep the callback short. All SDK calls, including Accept, happen outside it.
	events := make(chan tailshare.Event, 4)
	receiver, err := endpoint(bob, "alice", alice, "", func(ev tailshare.Event) {
		select {
		case events <- ev:
		default:
			cancel()
		}
	})
	if err != nil {
		return err
	}
	defer receiver.Close()
	sender, err := endpoint(alice, "bob", bob, listener.Addr().String(), func(tailshare.Event) {})
	if err != nil {
		return err
	}
	defer sender.Close()
	served := make(chan error, 1)
	go func() { served <- receiver.Serve(listener) }()
	sent := make(chan error, 1)
	go func() { sent <- sender.SendText(ctx, "bob", "Hello from TailShare!") }()

	received := false
	for sent != nil || !received {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-served:
			if err == nil {
				return errors.New("listener stopped")
			}
			return err
		case err := <-sent:
			if errors.Is(err, tailshare.ErrRejected) {
				fmt.Fprintln(out, "Declined.")
				return nil
			}
			if err != nil {
				return err
			}
			sent = nil
		case ev := <-events:
			switch ev.Type {
			case "offer":
				fmt.Fprintf(out, "Offer from %s (%s, %d bytes). Accept? [y/N] ", ev.PeerID, ev.Kind, ev.Total)
				answer := make(chan bool, 1)
				go func() {
					scanner := bufio.NewScanner(in)
					answer <- scanner.Scan() && strings.EqualFold(strings.TrimSpace(scanner.Text()), "y")
				}()
				var accepted bool
				select {
				case <-ctx.Done():
					return ctx.Err()
				case accepted = <-answer:
				}
				if accepted {
					err = receiver.Accept(ev.ID)
				} else {
					err = receiver.Reject(ev.ID)
				}
				if err != nil {
					return err
				}
			case "received":
				fmt.Fprintf(out, "Received %q\n", ev.Text)
				received = true
			}
		}
	}
	return nil
}
