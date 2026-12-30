// Fixed fixtures for interoperability with the upstream Linux CLI.
// Run through check-linux.sh inside a private loopback-only namespace.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/netip"
	"os"
	"strings"
	"time"

	ts "github.com/bropines/tailshare"
	ls "github.com/bropines/tailshare/transport/localsend"
)

const message = "https://example.org/tailshare-v2-test"
const body = "TailShare LocalSend v2 file\n"

func main() {
	mode := flag.String("mode", "", "send or receive")
	pin := flag.String("pin", "", "CLI certificate fingerprint")
	flag.Parse()
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	cert, err := ts.LoadIdentity("adapter.pem")
	if err != nil {
		log.Fatal(err)
	}
	received := make(chan ls.Receipt, 4)
	cwd, err := os.Getwd()
	if err != nil {
		log.Fatal(err)
	}
	cfg := ls.Config{Local: netip.MustParsePrefix("127.0.0.1/8"), Alias: "TailShare test", Certificate: cert, MaxBytes: 1 << 20, Inbox: cwd,
		Allow: func(p string, _ ls.Permission) bool { return p == *pin },
		Confirm: func(ctx context.Context, o ls.Offer) bool {
			if len(o.Files) == 0 {
				return o.Text == message
			}
			return len(o.Files) == 1 && o.Files[0].Name == "fixture.bin" && o.Files[0].Size == int64(len(body))
		},
		Received: func(r ls.Receipt) { received <- r },
	}
	if *mode == "send" {
		cfg.Port = 53318
	}
	a, err := ls.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	switch *mode {
	case "send":
		p, err := a.Register(ctx, ls.Peer{Address: netip.MustParseAddrPort("127.0.0.1:53317"), Fingerprint: *pin})
		if err != nil {
			log.Fatal("register: ", err)
		}
		if err = a.SendText(ctx, p, message); err != nil {
			log.Fatal("send text: ", err)
		}
		f, err := os.Open("source.bin")
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		if err = a.SendFiles(ctx, p, []ls.Source{{File: f, Name: "fixture.bin"}}); err != nil {
			log.Fatal("send file: ", err)
		}
	case "receive":
		done := make(chan error, 1)
		go func() { done <- a.Serve(ctx) }()
		for i := 0; i < 2; i++ {
			select {
			case <-ctx.Done():
				log.Fatal(ctx.Err())
			case err := <-done:
				log.Fatal(err)
			case r := <-received:
				if i == 0 && r.Text != message {
					log.Fatal("text mismatch")
				}
				if i == 1 {
					if len(r.Paths) != 1 || !strings.HasSuffix(r.Paths[0], ".bin") {
						log.Fatal("no file")
					}
					data, err := os.ReadFile(r.Paths[0])
					if err != nil || string(data) != body {
						log.Fatal("file mismatch")
					}
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
		stop()
		<-done
	default:
		log.Fatal("expected send or receive")
	}
	fmt.Println(*mode, "text + file OK")
}
