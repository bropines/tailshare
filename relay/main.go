// SPDX-License-Identifier: AGPL-3.0-only
//go:build linux

package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
)

const timeout = 30 * time.Minute

func private(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return "", errors.New("expected small private regular file (0600)")
	}
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

func token(path string) (string, error) {
	value, err := private(path)
	if err != nil {
		return "", err
	}
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != 32 || strings.ToLower(value) != value {
		return "", errors.New("expected 64 lowercase hex characters")
	}
	return value, nil
}

func generate(path string, identity bool) error {
	var value, public string
	if identity {
		key, err := age.GenerateX25519Identity()
		if err != nil {
			return err
		}
		value, public = key.String(), key.Recipient().String()
	} else {
		var b [32]byte
		rand.Read(b[:])
		value = hex.EncodeToString(b[:])
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, value)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if identity {
		fmt.Println(public)
	}
	return nil
}

type client struct {
	http          *http.Client
	origin, token string
}

func newClient(base, secret string) (client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return client{}, errors.New("provide a bare HTTPS origin")
	}
	return client{&http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableCompression: true},
	}, "https://" + u.Host, secret}, nil
}

func (c client) request(method, path string, body io.Reader, status int) (io.ReadCloser, error) {
	req, err := http.NewRequest(method, c.origin+"/objects"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != status {
		resp.Body.Close()
		return nil, fmt.Errorf("relay HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (c client) send(path, recipient string) (string, error) {
	key, err := age.ParseX25519Recipient(recipient)
	if err != nil {
		return "", err
	}
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("expected regular input file")
	}
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		dst, err := age.Encrypt(w, key)
		if err == nil {
			var n int64
			n, err = io.Copy(dst, src)
			if err == nil && n != info.Size() {
				err = errors.New("input size changed")
			}
			if err == nil {
				err = dst.Close()
			}
		}
		w.CloseWithError(err)
		done <- err
	}()
	body, err := c.request("POST", "", r, 201)
	r.Close()
	writeErr := <-done
	if err != nil {
		return "", err
	}
	defer body.Close()
	if writeErr != nil {
		return "", writeErr
	}
	data, err := io.ReadAll(io.LimitReader(body, 34))
	id := strings.TrimSpace(string(data))
	if err != nil || !validID.MatchString(id) {
		return "", errors.New("invalid deposit receipt")
	}
	return id, nil
}

func (c client) receive(id, identity, path string, limit int64) error {
	if !validID.MatchString(id) || limit <= 0 || path == "" {
		return errors.New("need valid ID, output and positive byte limit")
	}
	key, err := age.ParseX25519Identity(identity)
	if err != nil {
		return err
	}
	body, err := c.request("GET", "/"+id, nil, 200)
	if err != nil {
		return err
	}
	defer body.Close()
	src, err := age.Decrypt(body, key)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tailshare-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	// Read through authenticated EOF even at the exact limit.
	_, err = io.Copy(f, http.MaxBytesReader(nil, io.NopCloser(src), limit))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return os.Link(f.Name(), path)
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
		return generate(*file, command == "keygen")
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
		a, err := token(*deposit)
		if err != nil {
			return err
		}
		b, err := token(*download)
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
		secret, err := token(*auth)
		if err != nil {
			return err
		}
		c, err := newClient(*base, secret)
		if err != nil {
			return err
		}
		if command == "send" {
			receipt, err := c.send(*file, *recipient)
			if err == nil {
				fmt.Println(receipt)
			}
			return err
		}
		value, err := private(*identity)
		if err != nil {
			return err
		}
		return c.receive(*id, value, *file, *max)
	default:
		return errors.New("unknown command")
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
