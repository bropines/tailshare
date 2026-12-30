// SPDX-License-Identifier: AGPL-3.0-only
//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/bropines/tailshare/relay/client"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (*spool, client.Client, client.Client) {
	t.Helper()
	s := &spool{dir: filepath.Join(t.TempDir(), "store"), quota: 1 << 20, ttl: time.Hour, deposit: strings.Repeat("a", 64), download: strings.Repeat("b", 64)}
	lock, err := s.start()
	check(t, err)
	t.Cleanup(func() { lock.Close() })
	srv := httptest.NewTLSServer(s)
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c, err := client.New(srv.URL, s.deposit, roots)
	check(t, err)
	d, err := client.New(srv.URL, s.download, roots)
	check(t, err)
	return s, c, d
}

func TestTransfer(t *testing.T) {
	s, c, d := setup(t)
	key, err := age.GenerateX25519Identity()
	check(t, err)
	input := filepath.Join(t.TempDir(), "private")
	data := bytes.Repeat([]byte("private file"), 16000)
	check(t, os.WriteFile(input, data, 0600))
	id, digest, err := c.SendWithDigest(t.Context(), input, key.Recipient().String())
	check(t, err)
	stored := filepath.Join(s.dir, id)
	cipher, err := os.ReadFile(stored)
	check(t, err)
	if bytes.Contains(cipher, data[:64]) {
		t.Fatal("plaintext stored")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "received")
	limit := int64(len(data))
	if digest != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatal("incorrect plaintext digest")
	}
	for _, invalid := range []string{"", strings.Repeat("a", 63), strings.Repeat("z", 64), strings.Repeat("0", 64)} {
		err = d.ReceiveVerified(t.Context(), id, key.String(), out, limit, invalid, func(string) error { t.Fatal("marked before SHA-256 verification"); return nil })
		if err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("expected digest error, got %v", err)
		}
		files, err := os.ReadDir(dir)
		check(t, err)
		if len(files) != 0 {
			t.Fatal("verification failure left plaintext")
		}
	}
	blocked := errors.New("mark failed")
	err = d.Receive(t.Context(), id, key.String(), out, limit, func(tmp string) error {
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatal("published before marking")
		}
		b, err := os.ReadFile(tmp)
		check(t, err)
		if !bytes.Equal(b, data) {
			t.Fatal("mark ran before complete download")
		}
		return blocked
	})
	if !errors.Is(err, blocked) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	check(t, err)
	if len(entries) != 0 {
		t.Fatal("mark failure left plaintext")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = d.Receive(ctx, id, key.String(), out, limit, func(string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	check(t, d.ReceiveVerified(t.Context(), id, key.String(), out, limit, strings.ToUpper(digest), nil))
	actual, err := os.ReadFile(out)
	check(t, err)
	if !bytes.Equal(data, actual) {
		t.Fatal("bad content")
	}
	check(t, os.WriteFile(out, []byte("existing"), 0600))
	if d.Receive(t.Context(), id, key.String(), out, limit, nil) == nil {
		t.Fatal("overwrite")
	}
	actual, err = os.ReadFile(out)
	check(t, err)
	if string(actual) != "existing" {
		t.Fatal("modified destination")
	}
	check(t, os.Remove(out))
	if d.Receive(t.Context(), id, key.String(), out, limit-1, nil) == nil {
		t.Fatal("plaintext limit ignored")
	}
	cipher[len(cipher)-1] ^= 1
	for _, bad := range [][]byte{cipher, cipher[:len(cipher)-32]} {
		check(t, os.WriteFile(stored, bad, 0600))
		if d.Receive(t.Context(), id, key.String(), out, limit, nil) == nil {
			t.Fatal("accepted corrupt object")
		}
		entries, err := os.ReadDir(dir)
		check(t, err)
		if len(entries) != 0 {
			t.Fatal("plaintext leak")
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	check(t, os.Chtimes(stored, old, old))
	if err := d.Receive(t.Context(), id, key.String(), out, limit, nil); err == nil {
		t.Fatal("served expired object")
	}
	s.cleanup()
	if _, err := os.Stat(stored); !os.IsNotExist(err) {
		t.Fatal("expired object retained")
	}
}

func TestPolicy(t *testing.T) {
	s, _, _ := setup(t)
	if lock, err := s.start(); err == nil {
		lock.Close()
		t.Fatal("second server")
	}
	for _, base := range []string{"http://127.0.0.1", "https://u@host", "https://host?token=secret", "https://host/path"} {
		if _, err := client.New(base, "", nil); err == nil {
			t.Fatal(base)
		}
	}
	for _, test := range []struct {
		method, path, token string
		status              int
	}{
		{"POST", "/objects", s.download, 401}, {"POST", "/objects", "", 401},
		{"GET", "/objects/" + strings.Repeat("a", 32), s.deposit, 401},
		{"GET", "/objects/../file", s.download, 404},
		{"GET", "/objects/%2e%2e%2ffile", s.download, 400},
		{"POST", "/objects?token=bad", s.deposit, 400},
		{"POST", "/objects", s.deposit, 413},
	} {
		r := httptest.NewRequest(test.method, test.path, strings.NewReader(strings.Repeat("x", 1<<20+1)))
		r.ContentLength = -1
		r.Header.Set("Authorization", "Bearer "+test.token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != test.status {
			t.Fatalf("%v got %d", test, w.Code)
		}
	}
	entries, err := os.ReadDir(s.dir)
	check(t, err)
	if len(entries) != 1 || entries[0].Name() != ".tailshare-relay-v1" {
		t.Fatal("failed upload retained")
	}
	path := filepath.Join(t.TempDir(), "secret")
	_, err = client.Generate(path, false)
	check(t, err)
	_, err = client.Token(path)
	check(t, err)
	check(t, os.Chmod(path, 0644))
	if _, err := client.Token(path); err == nil {
		t.Fatal("public secret file")
	}
	if _, err := client.Generate(path, false); err == nil {
		t.Fatal("overwrote token")
	}
}

func TestNoRedirect(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			t.Error("redirect followed")
			return
		}
		http.Redirect(w, r, "/redirect", 302)
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c, err := client.New(srv.URL, "secret", roots)
	check(t, err)
	key, err := age.GenerateX25519Identity()
	check(t, err)
	if _, err = c.Send(t.Context(), os.Args[0], key.Recipient().String()); err == nil {
		t.Fatal("accepted redirect")
	}
}

func TestConnectionLimit(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	l := &boundedListener{Listener: ln}
	dial := func() net.Conn {
		c, err := net.DialTimeout("tcp4", ln.Addr().String(), 3*time.Second)
		check(t, err)
		t.Cleanup(func() { c.Close() })
		return c
	}
	for range maxPerIP - 1 {
		dial()
		extra, err := l.Accept()
		check(t, err)
		defer extra.Close()
	}
	dial()
	first, err := l.Accept()
	check(t, err)
	defer first.Close()
	excess := dial()
	check(t, excess.SetReadDeadline(time.Now().Add(3*time.Second)))
	next := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept()
		next <- c
	}()
	if _, err := excess.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatal("excess connection was not closed")
	}
	check(t, first.Close())
	dial()
	select {
	case c := <-next:
		if c == nil {
			t.Fatal("failed to accept another connection")
		}
		defer c.Close()
		first.Close()
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.active != maxPerIP {
			t.Fatal("double close released another slot")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connection slot not released")
	}
}

type heldDownload struct {
	*httptest.ResponseRecorder
	started chan<- struct{}
	resume  <-chan struct{}
}

func (w heldDownload) Write(b []byte) (int, error) {
	w.started <- struct{}{}
	<-w.resume
	return w.ResponseRecorder.Write(b)
}

func TestDownloadLimit(t *testing.T) {
	s, _, _ := setup(t)
	id := strings.Repeat("c", 32)
	check(t, os.WriteFile(filepath.Join(s.dir, id), []byte("data"), 0600))
	get := func(w http.ResponseWriter) {
		req := httptest.NewRequest("GET", "/objects/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+s.download)
		s.ServeHTTP(w, req)
	}
	started := make(chan struct{}, maxDownloads)
	resume := make(chan struct{})
	finished := make(chan struct{}, maxDownloads)
	for range maxDownloads {
		go func() {
			get(heldDownload{httptest.NewRecorder(), started, resume})
			finished <- struct{}{}
		}()
	}
	for range maxDownloads {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			close(resume)
			t.Fatal("downloads did not start")
		}
	}
	w := httptest.NewRecorder()
	get(w)
	close(resume)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("overload status %d", w.Code)
	}
	for range maxDownloads {
		<-finished
	}
	w = httptest.NewRecorder()
	get(w)
	if w.Code != http.StatusOK || w.Body.String() != "data" {
		t.Fatal("download slot not released")
	}
}
