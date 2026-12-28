//go:build p4lab

// Isolated two-host acceptance test. Run only inside a fresh scratch
// directory on each host. Exchange fingerprints from the "init" runs.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

type outage struct {
	sync.Mutex
	live                map[*socket]bool
	until               time.Time
	bytes, cut, retries int64
}
type socket struct {
	net.Conn
	o *outage
}

func (s *socket) Close() error {
	s.o.Lock()
	delete(s.o.live, s)
	s.o.Unlock()
	return s.Conn.Close()
}
func (s *socket) Write(b []byte) (int, error) {
	n, err := s.Conn.Write(b)
	o := s.o
	o.Lock()
	defer o.Unlock()
	o.bytes += int64(n)
	if o.bytes >= o.cut && o.until.IsZero() {
		o.until = time.Now().Add(6 * time.Second)
		fmt.Println("TCP outage 6s, wire bytes", o.bytes, "sockets", len(o.live))
		for c := range o.live {
			c.Conn.Close()
		}
	}
	return n, err
}

func hash(p string) string {
	f, err := os.Open(p)
	check(err)
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	check(err)
	return fmt.Sprintf("%x", h.Sum(nil))
}
func main() {
	root, err := os.Getwd()
	check(err)
	if filepath.Base(root) == "." || len(os.Args) < 2 {
		panic("scratch dir and mode required")
	}
	cert, err := ts.LoadIdentity(filepath.Join(root, "lab.pem"))
	check(err)
	if os.Args[1] == "init" {
		fmt.Println(ts.Fingerprint(cert))
		return
	}
	if len(os.Args) != 5 && len(os.Args) != 6 {
		panic("expected send|recv LOCAL_IP PEER_IP FINGERPRINT [STREAMS]")
	}
	streams := 4
	size := int64(3<<30) + 154321
	cut := int64(333 << 20)
	bench := len(os.Args) == 6
	if bench {
		streams, err = strconv.Atoi(os.Args[5])
		check(err)
		if streams < 1 || streams > ts.StreamLimit {
			panic("invalid stream limit")
		}
		size = (512 << 20) + 154321
		cut = 1 << 40
	}
	local, remote, pin := os.Args[2], os.Args[3], os.Args[4]
	if len(pin) != 64 || !net.ParseIP(local).IsPrivate() || !net.ParseIP(remote).IsPrivate() {
		panic("invalid settings")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	o := &outage{live: map[*socket]bool{}, cut: cut}
	events := make(chan ts.Event, 128)
	e, err := ts.New(ts.Config{MaxStreams: streams, Certificate: cert, ReceiveDir: filepath.Join(root, "inbox"), Pin: func(id string) string {
		if id == remote {
			return pin
		}
		return ""
	},
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			if c.RemoteAddr().(*net.TCPAddr).IP.String() != remote {
				return "", ts.ErrUntrusted
			}
			return remote, nil
		},
		Dial: func(ctx context.Context, id string) (net.Conn, error) {
			o.Lock()
			if time.Now().Before(o.until) {
				o.retries++
				o.Unlock()
				return nil, io.ErrUnexpectedEOF
			}
			o.Unlock()
			c, err := (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(local)}}).DialContext(ctx, "tcp4", remote+":48263")
			if err != nil {
				return nil, err
			}
			s := &socket{c, o}
			o.Lock()
			o.live[s] = true
			o.Unlock()
			return s, nil
		}, Event: func(ev ts.Event) { events <- ev }})
	check(err)
	defer e.Close()
	start := time.Now()
	if os.Args[1] == "recv" {
		l, err := net.Listen("tcp4", local+":48263")
		check(err)
		go e.Serve(l)
		fmt.Println("listening", l.Addr())
		offers, got := 0, 0
		for {
			select {
			case ev := <-events:
				switch ev.Type {
				case "offer":
					offers++
					if (ev.Kind == "link" && ev.Total == 25) || (ev.Kind == "file" && ev.Total == size && ev.Name == "lab.bin") || (ev.Kind == "batch" && ev.Total == 6) {
						check(e.Accept(ev.ID))
					} else {
						panic("unexpected offer")
					}
				case "received":
					got++
					fmt.Println("received", ev.Kind, ev.Done, time.Since(start))
					switch ev.Kind {
					case "link":
						if ev.URL != "https://example.org/p4lab" {
							panic("link")
						}
					case "batch":
						for _, name := range []string{"a", "b"} {
							data, err := os.ReadFile(filepath.Join(ev.Path, "sub", name))
							check(err)
							if string(data) != "p4!" {
								panic("batch")
							}
						}
					case "file":
						if offers != 3 || got != 3 {
							panic("priority")
						}
						fmt.Println("offers", offers, "SHA256", hash(ev.Path))
						time.Sleep(2 * time.Second)
						return
					}
				case "progress":
					fmt.Println("progress", ev.Done, ev.BytesPerSecond)
				default:
					panic(ev.Type)
				}
			case <-ctx.Done():
				panic("timeout")
			}
		}
	}
	if os.Args[1] != "send" {
		panic("mode")
	}
	check(e.Probe(ctx, remote))
	f, err := os.OpenFile("lab.bin", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	check(err)
	h := sha256.New()
	_, err = io.CopyN(io.MultiWriter(f, h), rand.Reader, size)
	check(err)
	check(f.Close())
	fmt.Printf("source %d SHA256 %x\n", size, h.Sum(nil))
	check(os.WriteFile("p4.txt", []byte("p4!"), 0600))
	done := make(chan error, 1)
	start = time.Now()
	go func() { done <- e.SendFile(ctx, remote, "lab.bin", "", "") }()
	priority := false
	for {
		select {
		case ev := <-events:
			fmt.Println("progress", ev.Done, ev.BytesPerSecond)
			if !priority && ev.Done >= 64<<20 {
				priority = true
				check(e.SendLink(ctx, remote, "https://example.org/p4lab"))
				check(e.SendBatch(ctx, remote, []ts.Item{{Name: "sub/a", Path: "p4.txt"}, {Name: "sub/b", Path: "p4.txt"}, {Name: "empty", Dir: true}}))
				fmt.Println("priority delivered", time.Since(start))
			}
		case err := <-done:
			check(err)
			o.Lock()
			fmt.Println("complete", time.Since(start), "bytes on wire", o.bytes, "failed dials", o.retries)
			if (!bench && o.retries == 0) || o.bytes > size+(64<<20) || !priority {
				panic("resume")
			}
			o.Unlock()
			return
		case <-ctx.Done():
			panic("timeout")
		}
	}
}
