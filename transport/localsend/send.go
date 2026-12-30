package localsend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Source keeps host ownership of a regular file. Do not modify the source
// before SendFiles returns. Reads start at zero without moving the offset.
type Source struct {
	File  *os.File
	Name  string
	Media string
}

// A transport is scoped to one pinned peer and one permission. RoundTrip
// never follows redirects and never uses an environment-provided proxy.
func (a *Adapter) transport(p Peer, perm Permission) (*http.Transport, error) {
	if !a.inLAN(p.Address.Addr()) || p.Address.Port() == 0 || !a.permitted(p.Fingerprint, perm) {
		return nil, ErrDenied
	}
	d := net.Dialer{Timeout: 6 * time.Second, LocalAddr: &net.TCPAddr{IP: a.cfg.Local.Addr().AsSlice()}}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13,
		// LocalSend uses self-signed certificates. Verify the pinned leaf below
		// instead of resolving a name against the machine trust store.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 || !strings.EqualFold(sum(cs.PeerCertificates[0].Raw), p.Fingerprint) || !a.permitted(p.Fingerprint, perm) {
				return ErrDenied
			}
			return nil
		},
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &a.cfg.Certificate, nil },
	}
	return &http.Transport{DialContext: d.DialContext, TLSClientConfig: cfg, DisableKeepAlives: true, DisableCompression: true, TLSHandshakeTimeout: 6 * time.Second, ResponseHeaderTimeout: 75 * time.Second, MaxResponseHeaderBytes: 16384}, nil
}

type guardedReader struct {
	reader  io.Reader
	ctx     context.Context
	allowed func() bool
}

func (g guardedReader) Read(b []byte) (int, error) {
	if err := g.ctx.Err(); err != nil {
		return 0, err
	}
	if !g.allowed() {
		return 0, ErrDenied
	}
	return g.reader.Read(b)
}

// RoundTrip may return before its request body is closed. Wait for the
// transport to stop reading before inspecting the hash or returning files
// to the caller, including when a peer rejects a request early.
type trackedBody struct {
	io.Reader
	done chan struct{}
	once sync.Once
}

func (b *trackedBody) Close() error { b.once.Do(func() { close(b.done) }); return nil }

func (a *Adapter) post(ctx context.Context, p Peer, perm Permission, path string, body io.Reader, n int64) (int, []byte, error) {
	tr, err := a.transport(p, perm)
	if err != nil {
		return 0, nil, err
	}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var r io.Reader = http.NoBody
	var tracker *trackedBody
	if n > 0 {
		tracker = &trackedBody{Reader: guardedReader{body, ctx, func() bool { return a.permitted(p.Fingerprint, perm) }}, done: make(chan struct{})}
		r = tracker
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+p.Address.String()+prefix+path, r)
	if err != nil {
		return 0, nil, ErrInvalid
	}
	req.ContentLength = n
	if strings.HasPrefix(path, "upload?") {
		req.Header.Set("Content-Type", "application/octet-stream")
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := tr.RoundTrip(req)
	if tracker != nil {
		defer func() { cancel(); <-tracker.done }()
	}
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	timer := time.AfterFunc(10*time.Second, cancel)
	defer timer.Stop()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSON+1))
	if err != nil || len(data) > maxJSON {
		return 0, nil, ErrProtocol
	}
	switch resp.StatusCode {
	case 200, 204:
		return resp.StatusCode, data, nil
	case 401:
		return 0, nil, ErrPIN
	case 403:
		return 0, nil, ErrDenied
	case 422:
		return 0, nil, ErrIntegrity
	}
	return 0, nil, ErrProtocol
}

// Register probes one explicitly selected peer using its verified pin.
func (a *Adapter) Register(ctx context.Context, p Peer) (Peer, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, _ := json.Marshal(a.info)
	_, data, err := a.post(ctx, p, Register, "register", bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return Peer{}, err
	}
	var d device
	if !parse(data, &d) || !validDevice(d) {
		return Peer{}, ErrProtocol
	}
	return Peer{p.Address, strings.ToLower(p.Fingerprint), d.Alias}, nil
}

type sourceReader struct {
	io.Reader
	file     *os.File
	original os.FileInfo
}

func (s sourceReader) unchanged() bool {
	if s.file == nil {
		return true
	}
	st, err := s.file.Stat()
	return err == nil && os.SameFile(s.original, st) && st.Size() == s.original.Size() && st.ModTime().Equal(s.original.ModTime())
}

// SendText sends the message in the LocalSend preview. The recipient may
// display this text without an additional confirmation.
func (a *Adapter) SendText(ctx context.Context, p Peer, text string) error {
	if !validText(text) || int64(len(text)) > a.cfg.MaxBytes {
		return ErrInvalid
	}
	id := token()
	size := int64(len(text))
	files := map[string]metadata{id: {ID: id, Name: id + ".txt", Type: "text/plain", Size: &size, Preview: &text}}
	return a.send(ctx, Offer{Peer: p, Permission: SendText, Text: text}, files, map[string]sourceReader{id: {Reader: strings.NewReader(text)}})
}

// SendFiles requires acceptance of the entire selection. LocalSend acks
// each file separately. A remote peer may retain files after cancellation.
func (a *Adapter) SendFiles(ctx context.Context, p Peer, src []Source) error {
	if len(src) == 0 || len(src) > MaxFiles {
		return ErrInvalid
	}
	if !a.inLAN(p.Address.Addr()) || p.Address.Port() == 0 || !a.permitted(p.Fingerprint, SendFile) {
		return ErrDenied
	}
	o := Offer{Peer: p, Permission: SendFile}
	files := map[string]metadata{}
	readers := map[string]sourceReader{}
	left := a.cfg.MaxBytes
	for _, s := range src {
		if s.Media == "" {
			s.Media = "application/octet-stream"
		}
		if s.File == nil || !safeName(s.Name) || !label(s.Media, 128) {
			return ErrInvalid
		}
		st, err := s.File.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() < 0 || st.Size() > left {
			return ErrInvalid
		}
		size := st.Size()
		left -= size
		id := token()
		files[id] = metadata{ID: id, Name: s.Name, Type: s.Media, Size: &size}
		readers[id] = sourceReader{io.NewSectionReader(s.File, 0, size), s.File, st}
		o.Files = append(o.Files, File{Name: s.Name, Media: s.Media, Size: size})
	}
	return a.send(ctx, o, files, readers)
}
func (a *Adapter) send(ctx context.Context, o Offer, files map[string]metadata, readers map[string]sourceReader) error {
	p := o.Peer
	if !a.inLAN(p.Address.Addr()) || p.Address.Port() == 0 || !a.confirm(ctx, o) {
		return ErrDenied
	}
	ctx, stop := context.WithTimeout(ctx, 8*time.Hour)
	defer stop()
	allowed := func() bool { return a.permitted(p.Fingerprint, o.Permission) }
	if o.Permission == SendFile {
		for id, m := range files {
			reader := readers[id]
			if !reader.unchanged() {
				return ErrIntegrity
			}
			h := sha256.New()
			n, err := io.Copy(h, guardedReader{reader, ctx, allowed})
			if err != nil {
				return err
			}
			if n != *m.Size || !reader.unchanged() {
				return ErrIntegrity
			}
			m.Hash = hex.EncodeToString(h.Sum(nil))
			files[id] = m
			reader.Reader = io.NewSectionReader(reader.file, 0, n)
			readers[id] = reader
		}
	}
	raw, err := json.Marshal(proposal{a.info, files})
	if err != nil || len(raw) > maxJSON {
		return ErrInvalid
	}
	code, data, err := a.post(ctx, p, o.Permission, "prepare-upload", bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return err
	}
	if code == 204 {
		if o.Permission == SendText {
			return nil
		}
		return ErrProtocol
	}
	var ready acceptance
	if !parse(data, &ready) || !label(ready.Session, 128) {
		return ErrProtocol
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _, _ = a.post(clean, p, o.Permission, "cancel?sessionId="+url.QueryEscape(ready.Session), nil, 0)
	}()
	if len(ready.Files) != len(files) {
		return ErrDenied
	}
	for id := range files {
		if !label(ready.Files[id], 256) {
			return ErrProtocol
		}
	}
	for id, m := range files {
		if !readers[id].unchanged() {
			return ErrIntegrity
		}
		q := url.Values{"sessionId": {ready.Session}, "fileId": {id}, "token": {ready.Files[id]}}
		h := sha256.New()
		_, _, err = a.post(ctx, p, o.Permission, "upload?"+q.Encode(), io.TeeReader(readers[id], h), *m.Size)
		if err != nil {
			return err
		}
		if !readers[id].unchanged() || m.Hash != "" && hex.EncodeToString(h.Sum(nil)) != m.Hash {
			return ErrIntegrity
		}
	}
	completed = true
	return nil
}
