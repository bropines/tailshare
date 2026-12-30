// SPDX-License-Identifier: AGPL-3.0-only
//go:build linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/bropines/tailshare/relay/client"
)

const timeout = 30 * time.Minute

func loadTLSKey(path string) ([]byte, error) {
	// Check and read the same open descriptor. Do not follow a final symlink
	// or wait on a FIFO supplied in place of a private key.
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	const maxKey = 1 << 20
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxKey {
		return nil, errors.New("expected private TLS key file (0600)")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKey+1))
	if err != nil || len(b) > maxKey {
		return nil, errors.New("cannot read private TLS key")
	}
	return b, nil
}

func relayServer(addr string, s *spool, pair tls.Certificate) *http.Server {
	// One request per connection. Disable multiplexing as well as keep-alive
	// so deadlines and authentication account for exactly one transfer.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	server := &http.Server{
		Addr: addr, Handler: s, ReadHeaderTimeout: 10 * time.Second, Protocols: protocols, ConnContext: relayContext,
		ReadTimeout: timeout, WriteTimeout: timeout,
		MaxHeaderBytes: 16384, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}},
	}
	server.SetKeepAlivesEnabled(false)
	return server
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New("usage: relay keygen|token|serve|send|receive [flags]")
	}
	command := os.Args[1]
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	file := flags.String("file", "", "input or new output path")
	base := flags.String("url", "", "HTTPS origin")
	auth := flags.String("token", "", "private token file")
	recipient := flags.String("recipient", "", "locally verified age1... public key")
	identity := flags.String("identity", "", "private age identity file")
	id := flags.String("id", "", "object ID to accept")
	addr := flags.String("listen", "127.0.0.1:8443", "HTTPS listener")
	cert := flags.String("cert", "", "TLS certificate chain")
	key := flags.String("key", "", "TLS private key")
	dir := flags.String("dir", "", "dedicated private spool")
	deposit := flags.String("deposit", "", "deposit token file")
	download := flags.String("download", "", "download token file")
	ttl := flags.Duration("ttl", 24*time.Hour, "object lifetime")
	quota := flags.Int64("quota", 1<<30, "total ciphertext bytes")
	max := flags.Int64("max", 1<<30, "maximum accepted plaintext bytes")
	flags.Parse(os.Args[2:])
	if flags.NArg() != 0 {
		return errors.New("unexpected positional argument")
	}
	switch command {
	case "keygen", "token":
		public, err := client.Generate(*file, command == "keygen")
		if err == nil && public != "" {
			fmt.Println(public)
		}
		return err
	case "serve":
		if *addr == "" || *dir == "" || *cert == "" || *key == "" {
			return errors.New("need listener, spool, TLS certificate and private key")
		}
		keyPEM, err := loadTLSKey(*key)
		if err != nil {
			return err
		}
		certPEM, err := os.ReadFile(*cert)
		if err != nil {
			return err
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return err
		}
		a, err := client.Token(*deposit)
		if err != nil {
			return err
		}
		b, err := client.Token(*download)
		if err != nil {
			return err
		}
		s := &spool{dir: *dir, deposit: a, download: b, ttl: *ttl, quota: *quota}
		lock, err := s.start()
		if err != nil {
			return err
		}
		defer lock.Close()
		server := relayServer(*addr, s, pair)
		ln, err := net.Listen("tcp", server.Addr)
		if err != nil {
			return err
		}
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					s.cleanup()
				}
			}
		}()
		defer func() { close(stop); <-done }()
		return server.ServeTLS(&boundedListener{Listener: ln}, "", "")
	case "send", "receive":
		secret, err := client.Token(*auth)
		if err != nil {
			return err
		}
		c, err := client.New(*base, secret, nil)
		if err != nil {
			return err
		}
		if command == "send" {
			receipt, err := c.Send(context.Background(), *file, *recipient)
			if err == nil {
				fmt.Println(receipt)
			}
			return err
		}
		value, err := client.Private(*identity)
		if err != nil {
			return err
		}
		return c.Receive(context.Background(), *id, value, *file, *max, nil)
	default:
		return errors.New("unknown command")
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
