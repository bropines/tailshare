//go:build linux

// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

var validID = regexp.MustCompile(`^[a-f0-9]{32}$`)

const (
	maxConnections = 32
	maxDownloads   = 8
)

// Limit sockets before TLS handshakes, including clients that never send headers.
type boundedListener struct {
	net.Listener
	slots chan struct{}
}

type boundedConn struct {
	net.Conn
	release func()
}

func (l *boundedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &boundedConn{c, sync.OnceFunc(func() { <-l.slots })}, nil
		default:
			c.Close()
		}
	}
}

func (c *boundedConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

type spool struct {
	downloads              chan struct{}
	dir, deposit, download string
	quota                  int64
	ttl                    time.Duration
	upload                 sync.Mutex
	mu                     sync.Mutex
	readers                map[string]int
}

func (s *spool) start() (*os.File, error) {
	if s.quota <= 0 || s.ttl <= 0 || s.deposit == s.download {
		return nil, errors.New("require positive quota and TTL and distinct secrets")
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return nil, err
	}
	info, err := d.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		d.Close()
		return nil, errors.New("need private spool directory (0700)")
	}
	if err = unix.Flock(int(d.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		d.Close()
		return nil, err
	}
	// Refuse unrelated nonempty directories before cleanup can remove anything.
	entries, err := d.ReadDir(1)
	if err != nil && err != io.EOF {
		d.Close()
		return nil, err
	}
	marker := filepath.Join(s.dir, ".tailshare-relay-v1")
	if len(entries) == 0 {
		if err := os.WriteFile(marker, []byte("TailShare relay v1\n"), 0600); err != nil {
			d.Close()
			return nil, err
		}
	} else if data, err := os.ReadFile(marker); err != nil || string(data) != "TailShare relay v1\n" {
		d.Close()
		return nil, errors.New("use a dedicated empty spool or an existing relay spool")
	}
	s.downloads = make(chan struct{}, maxDownloads)
	s.readers = make(map[string]int)
	if _, err = s.sweep(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Only the upload lock holder may remove unfinished deposits. Readers
// pin their inode so expired downloads continue to count against quota.
func (s *spool) sweep() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, err
	}
	var count int
	left := s.quota
	for _, entry := range entries {
		name := entry.Name()
		if name == ".tailshare-relay-v1" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() {
			return 0, errors.New("unexpected spool entry")
		}
		if strings.HasPrefix(name, ".incoming-") || validID.MatchString(name) && time.Since(info.ModTime()) >= s.ttl && s.readers[name] == 0 {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
				return 0, err
			}
			continue
		}
		if !validID.MatchString(name) {
			return 0, errors.New("unexpected spool file")
		}
		count++
		left -= min(left, info.Size())
	}
	if count >= 4096 {
		return 0, nil
	}
	return left, nil
}

func (s *spool) cleanup() {
	if s.upload.TryLock() {
		defer s.upload.Unlock()
		if _, err := s.sweep(); err != nil {
			log.Print("spool cleanup failed: ", err)
		}
	}
}

func (s *spool) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" || r.URL.RawPath != "" {
		w.WriteHeader(400)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/objects/")
	secret := s.deposit
	switch {
	case r.Method == "POST" && r.URL.Path == "/objects":
	case r.Method == "GET" && id != r.URL.Path && validID.MatchString(id):
		secret = s.download
	default:
		w.WriteHeader(404)
		return
	}
	if secret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) != 1 {
		w.WriteHeader(401)
		return
	}
	if r.Method == "POST" {
		s.put(w, r)
		return
	}
	// One TLS connection may carry multiple HTTP/2 streams.
	select {
	case s.downloads <- struct{}{}:
		defer func() { <-s.downloads }()
		s.get(w, id)
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

func (s *spool) put(w http.ResponseWriter, r *http.Request) {
	if !s.upload.TryLock() {
		w.WriteHeader(503)
		return
	}
	defer s.upload.Unlock()
	left, err := s.sweep()
	if err != nil {
		w.WriteHeader(500)
		return
	}
	if left == 0 || r.ContentLength > left {
		w.WriteHeader(413)
		return
	}
	f, err := os.CreateTemp(s.dir, ".incoming-")
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, left))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		w.WriteHeader(413)
		return
	case err != nil || closeErr != nil:
		w.WriteHeader(500)
		return
	case n == 0:
		w.WriteHeader(400)
		return
	}
	var b [16]byte
	rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	if err := os.Link(f.Name(), filepath.Join(s.dir, id)); err != nil {
		w.WriteHeader(500)
		return
	}
	w.WriteHeader(201)
	fmt.Fprintln(w, id)
}

func (s *spool) get(w http.ResponseWriter, id string) {
	s.mu.Lock()
	f, err := os.Open(filepath.Join(s.dir, id))
	if err != nil {
		s.mu.Unlock()
		w.WriteHeader(404)
		return
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || time.Since(info.ModTime()) >= s.ttl {
		f.Close()
		s.mu.Unlock()
		w.WriteHeader(404)
		return
	}
	s.readers[id]++
	s.mu.Unlock()
	defer func() {
		f.Close()
		s.mu.Lock()
		s.readers[id]--
		if s.readers[id] == 0 {
			delete(s.readers, id)
		}
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
	if _, err := io.Copy(w, f); err != nil {
		panic(http.ErrAbortHandler)
	}
}
