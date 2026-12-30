package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bropines/tailshare/lan"
	qr "github.com/skip2/go-qrcode"
)

const guestTTL = 5 * time.Minute

func guestCertificate(ip string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.ParseIP(ip)},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(guestTTL + time.Minute),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// Filter before the TLS handshake, even if an off-subnet route exists.
type guestListener struct {
	net.Listener
	adapter *lan.Adapter
}

func (l guestListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if _, err = l.adapter.Identify(context.Background(), c); err == nil {
			return c, nil
		}
		c.Close()
	}
}

const guestScript = `const token=location.hash.slice(1);
history.replaceState(null,"","/");
if (/^[A-Za-z0-9_-]{43}$/.test(token)) {
 document.querySelector("input").value=token;
 document.querySelector("button").disabled=false;
} else {
 document.querySelector("p").textContent="Scan the original QR code again.";
}`

const guestPage = `<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1">
<title>TailShare Guest</title><h1>TailShare Guest</h1>
<p>Download once. Only continue if you verified the certificate and trust the sender.</p>
<form method=post action="/download"><input type=hidden name=token><button disabled>Download file</button></form>
<noscript>JavaScript is required to read the QR code.</noscript><script>` + guestScript + `</script>`

type guestShare struct {
	host, token string
	expires     time.Time
	file        *os.File
	info        os.FileInfo
	claimed     atomic.Bool
	done        chan error
}

func (g *guestShare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	hash := sha256.Sum256([]byte(guestScript))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'sha256-"+base64.StdEncoding.EncodeToString(hash[:])+"'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	if r.TLS == nil || r.Host != g.host || !time.Now().Before(g.expires) || g.claimed.Load() {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet && r.RequestURI == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, guestPage)
		return
	}
	if r.Method != http.MethodPost || r.RequestURI != "/download" || r.Header.Get("Origin") != "https://"+g.host || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128)
	if r.ParseForm() != nil || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("token")), []byte(g.token)) != 1 || !time.Now().Before(g.expires) || !g.claimed.CompareAndSwap(false, true) {
		http.NotFound(w, r)
		return
	}
	info, err := g.file.Stat()
	if err != nil || info.Size() != g.info.Size() || !info.ModTime().Equal(g.info.ModTime()) {
		http.Error(w, "File changed", http.StatusConflict)
		g.done <- errors.New("source changed, select it again")
		return
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	_, err = io.CopyN(w, g.file, info.Size())
	if err == nil {
		err = http.NewResponseController(w).Flush()
	}
	g.done <- err
}

func runGuest(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: guest <private-ipv4> <file>")
	}
	adapter, err := lan.Open(args[0])
	if err != nil {
		return err
	}
	f, info, err := openChecked(args[1], nil)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Printf("Share %q (%d bytes) once with anyone on this subnet holding the QR code? Type SHARE to allow: ", args[1], info.Size())
	answer := make(chan bool, 1)
	go func() {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		answer <- err == nil && strings.TrimSpace(line) == "SHARE"
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case ok := <-answer:
		if !ok {
			return errors.New("guest sharing cancelled")
		}
	}
	return guestServe(ctx, args[0], adapter, f, info, os.Stdout, false)
}
func guestServe(ctx context.Context, ip string, adapter *lan.Adapter, f *os.File, info os.FileInfo, out io.Writer, gui bool) error {
	cert, err := guestCertificate(ip)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(ip, "0"))
	if err != nil {
		return err
	}
	defer listener.Close()
	var secret [32]byte
	if _, err = rand.Read(secret[:]); err != nil {
		return err
	}
	share := &guestShare{
		host:  listener.Addr().String(),
		token: base64.RawURLEncoding.EncodeToString(secret[:]),
		file:  f, info: info,
		expires: time.Now().Add(guestTTL),
		done:    make(chan error, 1),
	}
	url := "https://" + share.host + "/"
	code, err := qr.New(url+"#"+share.token, qr.Medium)
	if err != nil {
		return err
	}
	if gui {
		if w, ok := out.(*toolWriter); ok {
			png, err := code.PNG(320)
			if err != nil {
				return err
			}
			select {
			case w.events <- uiMsg{"type": "tool", "id": "guest", "action": "output", "value": "", "qr": base64.StdEncoding.EncodeToString(png)}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if _, err = fmt.Fprintf(out, "Guest HTTPS (5 min)\nSHA-256 %X\n%s\n", sha256.Sum256(cert.Certificate[0]), url+"#"+share.token); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(out, "Guest HTTPS %s (5 minutes to start, Ctrl+C to stop)\nBefore accepting the self-signed certificate, compare the browser's full SHA-256 certificate fingerprint with this terminal. Stop if unavailable or different. Never install the certificate.\nSHA-256 %X\nKeep this QR code private (dark terminal):\n%s", url, sha256.Sum256(cert.Certificate[0]), code.ToSmallString(false))
	}
	srv := &http.Server{
		Handler:        share,
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   time.Hour,
		MaxHeaderBytes: 8192,
		ErrorLog:       log.New(io.Discard, "", 0),
		TLSConfig:      &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}},
	}
	defer srv.Close()
	failed := make(chan error, 1)
	go func() { failed <- srv.ServeTLS(guestListener{listener, adapter}, "", "") }()
	expiry := time.NewTimer(time.Until(share.expires))
	defer expiry.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-failed:
			return err
		case <-expiry.C:
			if share.claimed.CompareAndSwap(false, true) {
				return errors.New("guest QR expired")
			}
		case err := <-share.done:
			if err != nil {
				return err
			}
			drain, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			// The response has flushed. Speculative preconnects may still
			// be waiting for their first request. Close them on timeout.
			if err := srv.Shutdown(drain); !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			return ctx.Err()
		}
	}
}
