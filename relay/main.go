// SPDX-License-Identifier: AGPL-3.0-only
//go:build linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/bropines/tailshare/relay/client"
)

const timeout = 30 * time.Minute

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
		info, err := os.Stat(*key)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errors.New("expected private TLS key file (0600)")
		}
		pair, err := tls.LoadX509KeyPair(*cert, *key)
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
		go func() {
			for range time.Tick(time.Minute) {
				s.cleanup()
			}
		}()
		server := &http.Server{
			Addr: *addr, Handler: s, ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout: timeout, WriteTimeout: timeout, IdleTimeout: 30 * time.Second,
			MaxHeaderBytes: 16384, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}},
		}
		ln, err := net.Listen("tcp", server.Addr)
		if err != nil {
			return err
		}
		return server.ServeTLS(&boundedListener{ln, make(chan struct{}, maxConnections)}, "", "")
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
