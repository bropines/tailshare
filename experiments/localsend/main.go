// A loopback-only experiment for one synthetic link. No production SDK dependency.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"strings"
	"time"
)

const endpoint = "127.0.0.1:53317"
const prefix = "/api/localsend/v2/"
const testURL = "https://example.org/tailshare-v2-test"

type metadata struct {
	ID      string `json:"id"`
	Name    string `json:"fileName"`
	Type    string `json:"fileType"`
	Size    int    `json:"size"`
	Preview string `json:"preview"`
}

type offer struct {
	Info  map[string]any      `json:"info"`
	Files map[string]metadata `json:"files"`
}

func digest(b []byte) string { return fmt.Sprintf("%X", sha256.Sum256(b)) }

func identity() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	raw, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: key}, nil
}

func pinned(cert tls.Certificate, pin string, server bool) (*tls.Config, error) {
	data, err := hex.DecodeString(pin)
	if err != nil || len(data) != 32 {
		return nil, errors.New("expected SHA-256 leaf fingerprint, 64 hex digits")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 || !strings.EqualFold(digest(cs.PeerCertificates[0].Raw), pin) {
				return errors.New("certificate mismatch")
			}
			return nil
		}}
	if server {
		cfg.ClientAuth = tls.RequireAnyClientCert
	} else {
		cfg.InsecureSkipVerify = true
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &cert, nil }
	} // VerifyConnection pins the exact DER instead of a DNS name.
	return cfg, nil
}

func info(cert tls.Certificate) map[string]any {
	return map[string]any{"alias": "TailShare test", "version": "2.2", "deviceType": "desktop", "fingerprint": digest(cert.Certificate[0]), "port": 53317, "protocol": "https", "download": false}
}

func send(ctx context.Context, addr string, cfg *tls.Config) error {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	id := hex.EncodeToString(raw)
	payload, err := json.Marshal(offer{info(cfg.Certificates[0]), map[string]metadata{id: {id, id + ".txt", "text/plain", len(testURL), testURL}}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+addr+prefix+"prepare-upload", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 {
		return fmt.Errorf("expected 204, got %d", resp.StatusCode)
	}
	return nil
}

func receiver(cfg *tls.Config, received chan<- struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+prefix+"register", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(info(cfg.Certificates[0]))
	})
	mux.HandleFunc("POST "+prefix+"prepare-upload", func(w http.ResponseWriter, r *http.Request) {
		var o offer
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32768))
		if err != nil || json.Unmarshal(data, &o) != nil || len(o.Files) != 1 {
			w.WriteHeader(400)
			return
		}
		for id, m := range o.Files {
			if id == "" || id != m.ID || m.Type != "text/plain" || m.Preview != testURL || m.Size != len(testURL) {
				w.WriteHeader(403)
				return
			}
		}
		w.WriteHeader(204)
		select {
		case received <- struct{}{}:
		default:
		}
	})
	return mux
}

func receive(ctx context.Context, cfg *tls.Config) error {
	l, err := net.Listen("tcp4", endpoint)
	if err != nil {
		return err
	}
	defer l.Close()
	received := make(chan struct{}, 1)
	s := http.Server{Handler: receiver(cfg, received), ReadTimeout: 4 * time.Second, WriteTimeout: 4 * time.Second, MaxHeaderBytes: 8192}
	result := make(chan error, 1)
	go func() { result <- s.Serve(tls.NewListener(l, cfg)) }()
	defer s.Close()
	select {
	case <-received:
		return s.Shutdown(ctx)
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func main() {
	pin := flag.String("pin", "", "LocalSend SHA-256 leaf fingerprint")
	mode := flag.String("mode", "send", "send or receive the fixed synthetic URL on loopback")
	flag.Parse()
	if *mode != "send" && *mode != "receive" {
		log.Fatal("invalid mode")
	}
	cert, err := identity()
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := pinned(cert, *pin, *mode == "receive")
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if *mode == "receive" {
		err = receive(ctx, cfg)
	} else {
		err = send(ctx, endpoint, cfg)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(*mode, "OK", testURL)
}
