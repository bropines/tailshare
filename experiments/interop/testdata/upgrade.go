// Built with upgrade_legacy.go for release tags, or upgrade_store.go
// for an unversioned outbox profile and the SDK under test.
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

var unit atomic.Int64

type counter struct {
	net.Conn
	bytes *atomic.Int64
	pause context.CancelFunc
}

func (c counter) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	// One lane guarantees the first 4 MiB were acknowledged before the
	// next block starts. Progress callbacks are throttled on fast machines.
	if c.bytes.Add(int64(n)) >= (4<<20)+(512<<10) && c.pause != nil {
		c.pause()
	}
	return n, err
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func expect(ok bool, details ...any) {
	if !ok {
		panic(fmt.Sprint(details...))
	}
}

func main() {
	mode, version, dir := os.Args[1], os.Args[2], os.Args[3]
	source := filepath.Join(dir, "source")
	inbox := filepath.Join(dir, "inbox")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, pause := context.WithCancel(ctx)
	defer pause()
	local, err := ts.LoadIdentity(filepath.Join(dir, "sender.pem"))
	check(err)
	remote, err := ts.LoadIdentity(filepath.Join(dir, "receiver.pem"))
	check(err)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err)
	defer ln.Close()
	var sent atomic.Int64
	events := make(chan ts.Event, 16)
	cfg := ts.Config{
		Certificate: local, MaxStreams: 1,
		Pin: func(string) string { return ts.Fingerprint(remote) },
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			if !c.RemoteAddr().(*net.TCPAddr).IP.IsLoopback() {
				return "", net.ErrClosed
			}
			return "fixture", nil
		},
		Dial: func(ctx context.Context, _ string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, "tcp4", ln.Addr().String())
			if err != nil {
				return nil, err
			}
			w := counter{Conn: c, bytes: &sent}
			if mode == "pause" {
				w.pause = pause
			}
			return w, nil
		},
		Event: func(ts.Event) {},
	}
	receiver := cfg
	receiver.Certificate = remote
	receiver.Pin = func(string) string { return ts.Fingerprint(local) }
	receiver.ReceiveDir = inbox
	receiver.Event = func(ev ts.Event) {
		if ev.Type == "progress" {
			return
		}
		if mode == "crash" && ev.Type == "received" {
			// In the pinned old SDK the durable receipt has already been
			// published here, but the finish response still awaits this hook.
			os.Exit(73)
		}
		events <- ev
	}
	configureUpgrade(&cfg, &receiver, version, mode, dir)
	a, err := ts.New(cfg)
	check(err)
	defer a.Close()
	b, err := ts.New(receiver)
	check(err)
	finished := make(chan error, 1)
	go func() { finished <- b.Serve(ln) }()
	defer func() {
		check(b.Close())
		check(<-finished)
	}()
	deliver := func(name string, send func() error) {
		result := make(chan error, 1)
		go func() { result <- send() }()
		var accepted string
		// No send may complete before consent.
		select {
		case err := <-result:
			panic(fmt.Sprint("send returned before offer: ", err))
		case <-ctx.Done():
			panic(ctx.Err())
		case ev := <-events:
			expect(ev.Type == "offer" && ev.Kind == "file" && ev.Name == name && ev.PeerID == "fixture" && ev.ID != "", "wrong offer ", ev)
			accepted = ev.ID
			check(b.Accept(accepted))
		}
		select {
		case ev := <-events:
			expect(ev.ID == accepted && ev.Kind == "file" && ev.Name == name && ev.PeerID == "fixture", "unexpected terminal state ", ev)
			err := <-result
			if mode == "pause" {
				expect(ev.Type == "cancelled" && err != nil, "unexpected pause ", ev, err)
			} else {
				check(err)
				expect(ev.Type == "received" && ev.Total == ev.Done && ev.Path != "", "unexpected delivery ", ev)
			}
		case <-ctx.Done():
			panic(ctx.Err())
		}
	}
	if mode == "pause" || mode == "resume" {
		deliver("payload.bin", func() error { return a.SendFile(req, "fixture", source, "payload.bin", "application/octet-stream") })
		fmt.Println(sent.Load(), unit.Load())
	} else {
		queue(ctx, a, mode, dir, deliver)
	}
	expect(len(events) == 0, "extra receiver events")
}
