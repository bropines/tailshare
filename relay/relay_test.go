// SPDX-License-Identifier: AGPL-3.0-only
//go:build linux

package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (*spool, client, client) {
	t.Helper()
	s := &spool{dir: filepath.Join(t.TempDir(), "store"), quota: 1 << 20, ttl: time.Hour, deposit: strings.Repeat("a", 64), download: strings.Repeat("b", 64)}
	lock, err := s.start()
	check(t, err)
	t.Cleanup(func() { lock.Close() })
	srv := httptest.NewTLSServer(s)
	t.Cleanup(srv.Close)
	c, err := newClient(srv.URL, s.deposit)
	check(t, err)
	c.http.Transport = srv.Client().Transport
	d := c
	d.token = s.download
	return s, c, d
}

func TestTransfer(t *testing.T) {
	s, c, d := setup(t)
	key, err := age.GenerateX25519Identity()
	check(t, err)
	input := filepath.Join(t.TempDir(), "private")
	data := bytes.Repeat([]byte("private file"), 16000)
	check(t, os.WriteFile(input, data, 0600))
	id, err := c.send(input, key.Recipient().String())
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
	check(t, d.receive(id, key.String(), out, limit))
	actual, err := os.ReadFile(out)
	check(t, err)
	if !bytes.Equal(data, actual) {
		t.Fatal("bad content")
	}
	check(t, os.WriteFile(out, []byte("existing"), 0600))
	if d.receive(id, key.String(), out, limit) == nil {
		t.Fatal("overwrite")
	}
	actual, err = os.ReadFile(out)
	check(t, err)
	if string(actual) != "existing" {
		t.Fatal("modified destination")
	}
	check(t, os.Remove(out))
	if d.receive(id, key.String(), out, limit-1) == nil {
		t.Fatal("plaintext limit ignored")
	}
	cipher[len(cipher)-1] ^= 1
	for _, bad := range [][]byte{cipher, cipher[:len(cipher)-32]} {
		check(t, os.WriteFile(stored, bad, 0600))
		if d.receive(id, key.String(), out, limit) == nil {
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
	if _, err := d.request("GET", "/"+id, nil, 200); err == nil {
		t.Fatal("served expired object")
	}
	s.cleanup()
	if _, err := os.Stat(stored); !os.IsNotExist(err) {
		t.Fatal("expired object retained")
	}
}

func TestPolicy(t *testing.T) {
	s, c, d := setup(t)
	if lock, err := s.start(); err == nil {
		lock.Close()
		t.Fatal("second server")
	}
	for _, base := range []string{"http://127.0.0.1", "https://u@host", "https://host?token=secret", "https://host/path"} {
		if _, err := newClient(base, ""); err == nil {
			t.Fatal(base)
		}
	}
	for _, test := range []struct {
		method, path, token string
		status              int
	}{
		{"POST", "/objects", d.token, 401}, {"POST", "/objects", "", 401},
		{"GET", "/objects/" + strings.Repeat("a", 32), c.token, 401},
		{"GET", "/objects/../file", d.token, 404},
		{"GET", "/objects/%2e%2e%2ffile", d.token, 400},
		{"POST", "/objects?token=bad", c.token, 400},
		{"POST", "/objects", c.token, 413},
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
	check(t, generate(path, false))
	_, err = token(path)
	check(t, err)
	check(t, os.Chmod(path, 0644))
	if _, err := token(path); err == nil {
		t.Fatal("public secret file")
	}
	if generate(path, false) == nil {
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
	c, err := newClient(srv.URL, "secret")
	check(t, err)
	c.http.Transport = srv.Client().Transport
	if _, err = c.request("GET", "", nil, 200); err == nil {
		t.Fatal("accepted redirect")
	}
}

func TestConnectionLimit(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	l := &boundedListener{ln, make(chan struct{}, 1)}
	dial := func() net.Conn {
		c, err := net.DialTimeout("tcp4", ln.Addr().String(), 3*time.Second)
		check(t, err)
		t.Cleanup(func() { c.Close() })
		return c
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
		if len(l.slots) != 1 {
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
	s, _, d := setup(t)
	id := strings.Repeat("c", 32)
	check(t, os.WriteFile(filepath.Join(s.dir, id), []byte("data"), 0600))
	get := func(w http.ResponseWriter) {
		req := httptest.NewRequest("GET", "/objects/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+d.token)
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
