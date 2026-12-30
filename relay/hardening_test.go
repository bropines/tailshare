//go:build linux

// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func post(s *spool, data io.Reader) int {
	r := httptest.NewRequest("POST", "/objects", data)
	r.Header.Set("Authorization", "Bearer "+s.deposit)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code
}

// The reader reaches its second read only after the first write returns.
type stagedBody struct {
	waiting chan struct{}
	resume  chan struct{}
	first   bool
}

func (r *stagedBody) Read(buf []byte) (int, error) {
	if !r.first {
		r.first = true
		return copy(buf, "abc"), nil
	}
	close(r.waiting)
	<-r.resume
	return 0, io.EOF
}

func TestIndependentDepositsAndCleanup(t *testing.T) {
	s, _, _ := setup(t)
	s.quota = 6
	r := &stagedBody{waiting: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan int, 1)
	go func() { done <- post(s, r) }()
	select {
	case <-r.waiting:
	case <-time.After(5 * time.Second):
		close(r.resume)
		t.Fatal("no progress")
	}
	expired := filepath.Join(s.dir, strings.Repeat("c", 32))
	check(t, os.WriteFile(expired, []byte("expired"), 0600))
	old := time.Now().Add(-2 * time.Hour)
	check(t, os.Chtimes(expired, old, old))
	s.cleanup()
	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Error("expired object retained during deposit")
	}
	if got := post(s, strings.NewReader("over")); got != 413 {
		t.Error("inflight bytes not charged", got)
	}
	if got := post(s, strings.NewReader("xyz")); got != 201 {
		t.Error("independent upload blocked", got)
	}
	close(r.resume)
	if got := <-done; got != 201 {
		t.Fatal("first deposit failed", got)
	}
	if got := post(s, strings.NewReader("x")); got != 413 {
		t.Fatal("quota exceeded", got)
	}
}

func TestRelayTLSKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	check(t, os.WriteFile(path, []byte("private"), 0600))
	b, err := loadTLSKey(path)
	if err != nil || string(b) != "private" {
		t.Fatal("failed to read regular key", err)
	}
	link := filepath.Join(dir, "link")
	check(t, os.Symlink(path, link))
	if _, err := loadTLSKey(link); err == nil {
		t.Fatal("followed symlink")
	}
	check(t, os.Chmod(path, 0644))
	if _, err := loadTLSKey(path); err == nil {
		t.Fatal("accepted public key file")
	}
}

type fakePeer struct {
	net.Conn
	n int
}

func (c fakePeer) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(c.n)), Port: 4444}
}

func TestConnectionAdmission(t *testing.T) {
	l := &boundedListener{}
	claim := func(i int) *boundedConn {
		a, b := net.Pipe()
		t.Cleanup(func() { a.Close(); b.Close() })
		return l.reserve(fakePeer{a, i})
	}
	var active []*boundedConn
	for i := range maxPending {
		c := claim(i)
		if c == nil {
			t.Fatal("pending budget", i)
		}
		active = append(active, c)
	}
	if claim(100) != nil {
		t.Fatal("pending slot overflow")
	}
	for i := range maxConnections - maxPending {
		c := active[i]
		ctx := relayContext(t.Context(), tls.Server(c, &tls.Config{}))
		ctx.Value(connectionKey{}).(*boundedConn).admit()
		next := claim(maxPending + i)
		if next == nil {
			t.Fatal("pending slot not released", i)
		}
		active = append(active, next)
	}
	active[len(active)-1].admit()
	if claim(100) != nil {
		t.Fatal("socket limit overflow")
	}
	for _, c := range active {
		c.Close()
		c.Close()
	}
	if l.active != 0 || l.pending != 0 || len(l.byIP) != 0 {
		t.Fatal("leaked admission", l)
	}
}

func TestRelayConnectionClose(t *testing.T) {
	s, _, _ := setup(t)
	fixture := httptest.NewTLSServer(s)
	defer fixture.Close()
	server := relayServer("", s, fixture.TLS.Certificates[0])
	if server.Protocols.HTTP2() || !server.Protocols.HTTP1() {
		t.Fatal("one request per connection required")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	done := make(chan error, 1)
	go func() { done <- server.ServeTLS(&boundedListener{Listener: ln}, "", "") }()
	defer func() { server.Close(); <-done }()
	c := fixture.Client()
	for _, tc := range []struct {
		path string
		want int
	}{{"/", 404}, {"/objects", 401}} {
		resp, err := c.Post("https://"+ln.Addr().String()+tc.path, "application/octet-stream", strings.NewReader("a"))
		check(t, err)
		resp.Body.Close()
		if resp.StatusCode != tc.want || !resp.Close {
			t.Fatal(resp.StatusCode, resp.Close)
		}
	}
	// Follow refusals with a streaming request, exactly as the CLI does.
	req, err := http.NewRequestWithContext(t.Context(), "POST", "https://"+ln.Addr().String()+"/objects", io.NopCloser(strings.NewReader("hello")))
	check(t, err)
	req.Header.Set("Authorization", "Bearer "+s.deposit)
	resp, err := c.Do(req)
	check(t, err)
	defer resp.Body.Close()
	receipt, err := io.ReadAll(resp.Body)
	check(t, err)
	if resp.StatusCode != 201 || !resp.Close || !validID.MatchString(strings.TrimSpace(string(receipt))) {
		t.Fatal(resp.StatusCode, resp.Close)
	}

}

func TestProgressDeadline(t *testing.T) {
	var resets int
	fail := errors.New("deadline expired")
	set := func(deadline time.Time) error {
		resets++
		if diff := time.Until(deadline); diff <= 0 || diff > progressInterval {
			t.Fatal(diff)
		}
		if resets == 3 {
			return fail
		}
		return nil
	}
	src := bytes.NewReader(make([]byte, progressBytes*3))
	n, err := copyWithProgress(io.Discard, src, set)
	if !errors.Is(err, fail) || n != progressBytes*2 {
		t.Fatal(n, err, resets)
	}
}

type partialBody struct{}

func (partialBody) Read(buf []byte) (int, error) { return copy(buf, "xyz"), io.ErrUnexpectedEOF }

func TestIncompleteDeposit(t *testing.T) {
	s, _, _ := setup(t)
	s.quota = 3
	if got := post(s, partialBody{}); got == 201 {
		t.Fatal("published incomplete deposit")
	}
	if n := len(s.incoming); n != 0 {
		t.Fatal("leaked reservation", n)
	}
	if got := post(s, strings.NewReader("xyz")); got != 201 {
		t.Fatal("abandoned data still charged", got)
	}
}

func TestUploadLimit(t *testing.T) {
	s, _, _ := setup(t)
	resume := make(chan struct{})
	done := make(chan int, maxUploads)
	for range maxUploads {
		r := &stagedBody{waiting: make(chan struct{}), resume: resume}
		go func() { done <- post(s, r) }()
		select {
		case <-r.waiting:
		case <-time.After(5 * time.Second):
			close(resume)
			t.Fatal("no progress")
		}
	}
	got := post(s, strings.NewReader("hello"))
	close(resume)
	if got != http.StatusServiceUnavailable {
		t.Errorf("upload limit status %v", got)
	}
	for range maxUploads {
		if status := <-done; status != 201 {
			t.Error("failed upload", status)
		}
	}
}

type abortedBody struct{}

func (abortedBody) Read([]byte) (int, error) { panic(http.ErrAbortHandler) }
func TestDepositAbort(t *testing.T) {
	s, _, _ := setup(t)
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Fatal("expected abort")
			}
		}()
		post(s, io.MultiReader(strings.NewReader("partial"), abortedBody{}))
	}()
	if len(s.incoming) != 0 || s.free != s.quota || len(s.uploads) != 0 {
		t.Fatal("leaked upload")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != ".tailshare-relay-v1" {
		t.Fatal(entries, err)
	}
}
