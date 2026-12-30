//go:build linux

// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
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
	maxPerIP       = 4
	maxDownloads   = 8
	maxUploads     = 4
	// Leave room for admitted requests while handshakes or headers stall.
	maxPending = maxConnections - maxDownloads - maxUploads
)

// The IP limit applies to the actual TCP peer. Never rely on forwarded headers.
type boundedListener struct {
	net.Listener
	mu              sync.Mutex
	byIP            map[netip.Addr]int
	active, pending int
}

type boundedConn struct {
	net.Conn
	l        *boundedListener
	ip       netip.Addr
	admitted bool
	closed   bool
}

func (l *boundedListener) reserve(c net.Conn) *boundedConn {
	addr, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return nil
	}
	ip := addr.AddrPort().Addr().Unmap()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !ip.IsValid() || l.byIP[ip] >= maxPerIP || l.active >= maxConnections || l.pending >= maxPending {
		return nil
	}
	if l.byIP == nil {
		l.byIP = make(map[netip.Addr]int)
	}
	l.byIP[ip]++
	l.pending++
	l.active++
	return &boundedConn{Conn: c, l: l, ip: ip}
}

func (l *boundedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if b := l.reserve(c); b != nil {
			return b, nil
		}
		c.Close()
	}
}

type connectionKey struct{}

func relayContext(ctx context.Context, c net.Conn) context.Context {
	if secured, ok := c.(*tls.Conn); ok {
		c = secured.NetConn()
	}
	if b, ok := c.(*boundedConn); ok {
		return context.WithValue(ctx, connectionKey{}, b)
	}
	return ctx
}

func (c *boundedConn) admit() {
	c.l.mu.Lock()
	defer c.l.mu.Unlock()
	if !c.closed && !c.admitted {
		c.l.pending--
		c.admitted = true
	}
}

func (c *boundedConn) Close() error {
	err := c.Conn.Close()
	l := c.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if !c.closed {
		c.closed = true
		l.active--
		if !c.admitted {
			l.pending--
		}
		l.byIP[c.ip]--
		if l.byIP[c.ip] == 0 {
			delete(l.byIP, c.ip)
		}
	}
	return err
}

type spool struct {
	downloads              chan struct{}
	dir, deposit, download string
	quota                  int64
	ttl                    time.Duration
	uploads                chan struct{}
	incoming               map[string]int64 // reserved bytes per live temporary file
	free                   int64
	full                   bool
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
	s.uploads = make(chan struct{}, maxUploads)
	s.incoming = make(map[string]int64)
	s.downloads = make(chan struct{}, maxDownloads)
	s.readers = make(map[string]int)
	if err = s.sweepLocked(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Caller holds mu or is starting up. Sweep only removes orphaned temporary
// files. Live uploads reserve bytes before writing, so in-progress disk writes
// and expired files pinned by readers are always charged to the quota.
func (s *spool) sweepLocked() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	left := s.quota
	count := len(s.incoming)
	for _, n := range s.incoming {
		left -= min(left, n)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".tailshare-relay-v1" {
			continue
		}
		if _, active := s.incoming[name]; active {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("unexpected spool entry")
		}
		if strings.HasPrefix(name, ".incoming-") || validID.MatchString(name) && time.Since(info.ModTime()) >= s.ttl && s.readers[name] == 0 {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
				return err
			}
			continue
		}
		if !validID.MatchString(name) {
			return errors.New("unexpected spool file")
		}
		count++
		left -= min(left, info.Size())
	}
	s.full = count >= 4096
	s.free = left
	return nil
}

func (s *spool) cleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sweepLocked(); err != nil {
		log.Print("spool cleanup failed: ", err)
	}
}

func (s *spool) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "close")
	// An early rejection may leave a body that net/http tries to drain.
	// This socket will not be reused, so stop waiting when the handler returns.
	if r.ContentLength != 0 {
		defer func() { _ = http.NewResponseController(w).SetReadDeadline(time.Now()) }()
	}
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
	if c, ok := r.Context().Value(connectionKey{}).(*boundedConn); ok {
		c.admit()
	}
	if r.Method == "POST" {
		select {
		case s.uploads <- struct{}{}:
			defer func() { <-s.uploads }()
			s.put(w, r)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		return
	}
	select {
	case s.downloads <- struct{}{}:
		defer func() { <-s.downloads }()
		s.get(w, id)
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

// Reserve as the ciphertext arrives. An announced size never monopolizes
// free space, and the CLI's streaming requests need no Content-Length.
type depositWriter struct {
	spool *spool
	file  *os.File
	name  string
}

var errQuota = errors.New("spool quota exceeded")

func (s *spool) beginDeposit(length int64) (*depositWriter, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sweepLocked(); err != nil {
		return nil, err
	}
	if s.full || s.free == 0 || length > s.free {
		return nil, errQuota
	}
	f, err := os.CreateTemp(s.dir, ".incoming-")
	if err != nil {
		return nil, err
	}
	name := filepath.Base(f.Name())
	s.incoming[name] = 0
	return &depositWriter{s, f, name}, nil
}

func (d *depositWriter) Write(p []byte) (int, error) {
	s := d.spool
	n := int64(len(p))
	s.mu.Lock()
	if n > s.free {
		s.mu.Unlock()
		return 0, errQuota
	}
	s.free -= n
	s.incoming[d.name] += n
	s.mu.Unlock()
	return d.file.Write(p)
}

// A body reader can abort by panicking. Always close the descriptor and
// remove the reservation, and publish only after a successful sync and close.
func (d *depositWriter) stage(w http.ResponseWriter, r *http.Request) (id string, err error) {
	defer func() {
		err = errors.Join(err, d.file.Close())
		if err != nil {
			id = ""
		}
		err = errors.Join(err, d.finish(id))
	}()
	n, err := copyWithProgress(d, r.Body, http.NewResponseController(w).SetReadDeadline)
	if err != nil || n == 0 {
		return "", err
	}
	if err = d.file.Sync(); err != nil {
		return "", err
	}
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:]), nil
}

func (d *depositWriter) finish(id string) error {
	s := d.spool
	s.mu.Lock()
	defer s.mu.Unlock()
	defer delete(s.incoming, d.name)
	var err error
	if id != "" {
		err = os.Link(d.file.Name(), filepath.Join(s.dir, id))
	}
	if removeErr := os.Remove(d.file.Name()); removeErr != nil {
		// Charge the orphan until the next successful sweep.
		log.Print("spool temporary file cleanup failed: ", removeErr)
	} else if id == "" || err != nil {
		s.free += s.incoming[d.name]
	}
	return err
}

func (s *spool) put(w http.ResponseWriter, r *http.Request) {
	d, err := s.beginDeposit(r.ContentLength)
	if err != nil {
		if errors.Is(err, errQuota) {
			w.WriteHeader(413)
		} else {
			w.WriteHeader(500)
		}
		return
	}
	id, err := d.stage(w, r)
	switch {
	case errors.Is(err, errQuota):
		w.WriteHeader(413)
	case err != nil:
		w.WriteHeader(500)
	case id == "":
		w.WriteHeader(400)
	default:
		w.WriteHeader(201)
		fmt.Fprintln(w, id)
	}
}

const (
	progressInterval = 30 * time.Second
	progressBytes    = 32 << 10
)

// Require useful progress, not merely a trickle. An exact multiple needs
// one more read for EOF. Preserve the absolute transfer cap across renewals.
func copyWithProgress(dst io.Writer, src io.Reader, set func(time.Time) error) (int64, error) {
	end := time.Now().Add(timeout)
	var total, next int64
	buf := make([]byte, progressBytes)
	for {
		if total >= next {
			deadline := time.Now().Add(progressInterval)
			if deadline.After(end) {
				deadline = end
			}
			if err := set(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return total, err
			}
			next = total + progressBytes
		}
		n, err := src.Read(buf)
		if n > 0 {
			written, writeErr := dst.Write(buf[:n])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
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
	if _, err := copyWithProgress(w, f, http.NewResponseController(w).SetWriteDeadline); err != nil {
		panic(http.ErrAbortHandler)
	}
}
