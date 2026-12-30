package main

import (
	"crypto/tls"
	"crypto/x509"
	"github.com/bropines/tailshare/lan"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func newGuestTest(t *testing.T) *guestShare {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "guest*.txt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err = f.WriteString("example"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return &guestShare{host: "192.168.10.2:8901", token: strings.Repeat("a", 43), file: f, info: info, expires: time.Now().Add(time.Minute), done: make(chan error, 1)}
}

func guestPost(g *guestShare, origin, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/download", strings.NewReader("token="+token))
	r.Host = g.host
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func TestGuestConsentAndSingleUse(t *testing.T) {
	g := newGuestTest(t)
	origin := "https://" + g.host
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = g.host
	r.TLS = &tls.ConnectionState{}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), g.token) || strings.Contains(w.Body.String(), g.info.Name()) || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "button disabled") {
		t.Fatal("unsafe landing page")
	}
	if guestPost(g, origin, "wrong").Code != 404 || guestPost(g, "https://other.invalid", g.token).Code != 404 {
		t.Fatal("accepted invalid request")
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- guestPost(g, origin, g.token) }()
	}
	successes := 0
	for range 2 {
		res := <-responses
		if res.Code == 200 {
			successes++
			if res.Body.String() != "example" || !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") {
				t.Fatal("unexpected response")
			}
		} else if res.Code != 404 {
			t.Fatal(res.Code)
		}
	}
	if successes != 1 {
		t.Fatalf("%d downloads", successes)
	}
	if err := <-g.done; err != nil {
		t.Fatal(err)
	}
}

func TestGuestExpiryAndModification(t *testing.T) {
	g := newGuestTest(t)
	origin := "https://" + g.host
	g.expires = time.Now().Add(-time.Second)
	if guestPost(g, origin, g.token).Code != 404 {
		t.Fatal("expired code allowed")
	}
	g.expires = time.Now().Add(time.Minute)
	if err := g.file.Truncate(1); err != nil {
		t.Fatal(err)
	}
	if guestPost(g, origin, g.token).Code != 409 || <-g.done == nil {
		t.Fatal("changed source allowed")
	}
}

func TestGuestCertificateAndSubnet(t *testing.T) {
	const ip = "192.168.10.2"
	cert, err := guestCertificate(ip)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: ip}); err != nil {
		t.Fatal(err)
	}
	if leaf.VerifyHostname("192.168.10.3") == nil {
		t.Fatal("unexpected hostname")
	}
	adapter, err := lan.FromPrefix(netip.MustParsePrefix(ip + "/24"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err = l.(*net.TCPListener).SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if conn, err := (guestListener{l, adapter}).Accept(); err == nil {
		conn.Close()
		t.Fatal("accepted off-subnet connection")
	}
}

func TestGuestHTTPS(t *testing.T) {
	g := newGuestTest(t)
	server := httptest.NewUnstartedServer(g)
	g.host = server.Listener.Addr().String()
	cert, err := guestCertificate("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	page, err := client.Get(server.URL + "/#" + g.token)
	if err != nil {
		t.Fatal(err)
	}
	page.Body.Close()
	if page.StatusCode != 200 || page.TLS.Version != tls.VersionTLS13 {
		t.Fatal("HTTPS landing failed")
	}
	req, err := http.NewRequest(http.MethodPost, server.URL+"/download", strings.NewReader("token="+g.token))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", server.URL)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || string(data) != "example" {
		t.Fatalf("download: %q, %v", data, err)
	}
}
