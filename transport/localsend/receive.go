package localsend

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Serve binds only the chosen local address. The HTTPS endpoint and all
// pending sessions live until ctx is cancelled. Discover is separate.
func (a *Adapter) Serve(ctx context.Context) error {
	l, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(a.cfg.Local.Addr(), a.cfg.Port)))
	if err != nil {
		return err
	}
	return a.serve(ctx, l)
}

// Bound TLS handshakes as well as requests. TLS wraps limitedConn, so
// net/http still exposes the verified remote certificate to the handler.
type limitedListener struct {
	net.Listener
	slots chan struct{}
}
type limitedConn struct {
	net.Conn
	release func()
}

func (c *limitedConn) Close() error { defer c.release(); return c.Conn.Close() }
func (l limitedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &limitedConn{c, sync.OnceFunc(func() { <-l.slots })}, nil
		default:
			c.Close()
		}
	}
}

func (a *Adapter) serve(ctx context.Context, l net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &receiver{a: a, ctx: ctx}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{a.cfg.Certificate}, SessionTicketsDisabled: true, ClientAuth: tls.RequireAnyClientCert,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 1 {
				pin := sum(cs.PeerCertificates[0].Raw)
				if a.permitted(pin, Register) || a.permitted(pin, ReceiveFile) || a.permitted(pin, ReceiveText) {
					return nil
				}
			}
			return ErrDenied
		}}
	srv := &http.Server{Handler: r, BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 6 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 75 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	// Serve must not outlive its profile's callbacks or private inbox.
	var handlers sync.WaitGroup
	srv.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			handlers.Add(1)
		case http.StateClosed:
			handlers.Done()
		}
	}
	srv.SetKeepAlivesEnabled(false)
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(tls.NewListener(limitedListener{l, make(chan struct{}, 40)}, cfg))
	cancel()
	srv.Close()
	r.shutdown()
	handlers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return ctx.Err()
	}
	return err
}

type receiver struct {
	a       *Adapter
	ctx     context.Context
	mu      sync.Mutex
	busy    bool
	current *upload
}
type upload struct {
	offer     Offer
	session   string
	tokens    map[string]string
	indices   map[string]int
	paths     []string
	remaining int
	timer     *time.Timer
	cancel    context.CancelFunc
	ctx       context.Context
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	if q.Method != http.MethodPost || q.TLS == nil || len(q.TLS.PeerCertificates) != 1 || q.Context().Err() != nil {
		w.WriteHeader(403)
		return
	}
	addr, err := netip.ParseAddrPort(q.RemoteAddr)
	if err != nil || !r.a.inLAN(addr.Addr()) {
		w.WriteHeader(403)
		return
	}
	p := Peer{Address: addr, Fingerprint: sum(q.TLS.PeerCertificates[0].Raw)}
	switch q.URL.Path {
	case prefix + "register":
		if !r.a.permitted(p.Fingerprint, Register) {
			w.WriteHeader(403)
			return
		}
		var d device
		if !readJSON(w, q, &d) || !validDevice(d) || d.Port == 0 {
			w.WriteHeader(400)
			return
		}
		p.Address = netip.AddrPortFrom(addr.Addr(), d.Port)
		p.Alias = d.Alias
		if q.Context().Err() != nil || !r.a.permitted(p.Fingerprint, Register) {
			w.WriteHeader(403)
			return
		}
		if r.a.cfg.Found != nil {
			r.a.cfg.Found(p)
		}
		respond(w, r.a.info)
	case prefix + "prepare-upload":
		r.prepare(w, q, p)
	case prefix + "upload":
		r.receive(w, q, p)
	case prefix + "cancel":
		r.mu.Lock()
		u := r.current
		ok := matches(u, p, q.URL.Query().Get("sessionId"))
		if ok {
			r.clearLocked(u)
		}
		r.mu.Unlock()
		if !ok {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(200)
	default:
		w.WriteHeader(404)
	}
}
func readJSON(w http.ResponseWriter, q *http.Request, v any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, q.Body, maxJSON))
	return err == nil && parse(data, v)
}
func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (r *receiver) describe(p Peer, req proposal) (Offer, map[string]int, bool) {
	d := req.Info
	if !validDevice(d) || d.Port == 0 || len(req.Files) == 0 || len(req.Files) > MaxFiles {
		return Offer{}, nil, false
	}
	p.Address = netip.AddrPortFrom(p.Address.Addr(), d.Port)
	p.Alias = d.Alias
	o := Offer{Peer: p, Permission: ReceiveFile}
	ids := make([]string, 0, len(req.Files))
	for id := range req.Files {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	indices := map[string]int{}
	left := r.a.cfg.MaxBytes
	for i, id := range ids {
		m := req.Files[id]
		if !label(id, 128) || id != m.ID || !safeName(m.Name) || !label(m.Type, 128) || m.Size == nil || *m.Size < 0 || *m.Size > left || m.Hash != "" && !validPin(m.Hash) {
			return Offer{}, nil, false
		}
		left -= *m.Size
		if m.Preview != nil {
			if len(ids) != 1 || (m.Type != "text" && !strings.HasPrefix(m.Type, "text/")) || !validText(*m.Preview) || int64(len(*m.Preview)) != *m.Size || m.Hash != "" && !strings.EqualFold(m.Hash, sum([]byte(*m.Preview))) {
				return Offer{}, nil, false
			}
			o.Permission = ReceiveText
			o.Text = *m.Preview
			return o, nil, true
		}
		indices[id] = i
		o.Files = append(o.Files, File{Name: m.Name, Media: m.Type, Size: *m.Size, SHA256: strings.ToLower(m.Hash)})
	}
	return o, indices, true
}
func (r *receiver) prepare(w http.ResponseWriter, q *http.Request, p Peer) {
	var req proposal
	if !readJSON(w, q, &req) {
		w.WriteHeader(400)
		return
	}
	o, indices, ok := r.describe(p, req)
	if !ok {
		w.WriteHeader(400)
		return
	}
	if r.a.cfg.Received == nil || o.Permission == ReceiveFile && r.a.cfg.Inbox == "" || !r.a.permitted(p.Fingerprint, o.Permission) {
		w.WriteHeader(403)
		return
	}
	r.mu.Lock()
	if r.busy || r.current != nil {
		r.mu.Unlock()
		w.WriteHeader(409)
		return
	}
	r.busy = true
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.busy = false; r.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(q.Context(), 60*time.Second)
	defer cancel()
	if !r.a.confirm(ctx, o) {
		w.WriteHeader(403)
		return
	}
	if o.Permission == ReceiveText {
		r.a.cfg.Received(Receipt{Offer: o})
		w.WriteHeader(204)
		return
	}
	n := len(indices)
	u := &upload{offer: o, session: token(), tokens: map[string]string{}, indices: indices, paths: make([]string, n), remaining: n}
	answer := acceptance{u.session, map[string]string{}}
	for id := range indices {
		key := token()
		u.tokens[id] = key
		answer.Files[id] = key
	}
	r.mu.Lock()
	if r.ctx.Err() != nil {
		r.mu.Unlock()
		w.WriteHeader(403)
		return
	}
	r.startUploadLocked(u)
	r.mu.Unlock()
	respond(w, answer)
}

func matches(u *upload, p Peer, session string) bool {
	return u != nil && u.session == session && u.offer.Peer.Fingerprint == p.Fingerprint && u.offer.Peer.Address.Addr() == p.Address.Addr()
}
func (r *receiver) clearLocked(u *upload) {
	r.current = nil
	u.timer.Stop()
	u.cancel()
	root, err := r.a.openInbox()
	if err != nil {
		return
	}
	defer root.Close()
	for _, p := range u.paths {
		if p != "" {
			root.Remove(filepath.Base(p))
		}
	}
}
func (r *receiver) shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil {
		r.clearLocked(r.current)
	}
}
func (r *receiver) abort(u *upload) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current == u {
		r.clearLocked(u)
	}
}

func (r *receiver) receive(w http.ResponseWriter, q *http.Request, p Peer) {
	if !r.a.permitted(p.Fingerprint, ReceiveFile) {
		w.WriteHeader(403)
		return
	}
	args := q.URL.Query()
	id := args.Get("fileId")
	r.mu.Lock()
	u := r.current
	if !matches(u, p, args.Get("sessionId")) || u.tokens[id] == "" || u.tokens[id] != args.Get("token") {
		r.mu.Unlock()
		w.WriteHeader(403)
		return
	}
	delete(u.tokens, id)
	index := u.indices[id]
	f := u.offer.Files[index]
	r.mu.Unlock()
	success := false
	defer func() {
		if !success {
			r.abort(u)
		}
	}()
	if q.ContentLength >= 0 && q.ContentLength != f.Size {
		w.WriteHeader(400)
		return
	}
	root, err := r.a.openInbox()
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer root.Close()
	name := "ls-" + token() + ".bin"
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	path := filepath.Join(r.a.cfg.Inbox, name)
	defer func() {
		file.Close()
		if !success {
			root.Remove(name)
		}
	}()
	ctrl := http.NewResponseController(w)
	closed := make(chan struct{})
	stop := context.AfterFunc(u.ctx, func() { defer close(closed); _ = ctrl.SetReadDeadline(time.Now()) })
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	h := sha256.New()
	allowed := func() bool { return u.ctx.Err() == nil && r.a.permitted(p.Fingerprint, ReceiveFile) }
	source := guardedReader{q.Body, q.Context(), func() bool {
		_ = ctrl.SetReadDeadline(time.Now().Add(45 * time.Second))
		_ = ctrl.SetWriteDeadline(time.Now().Add(60 * time.Second))
		if !allowed() {
			return false
		}
		u.timer.Reset(90 * time.Second)
		return true
	}}
	n, err := io.Copy(io.MultiWriter(file, h), io.LimitReader(source, f.Size+1))
	if err != nil || n != f.Size {
		w.WriteHeader(400)
		return
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if f.SHA256 != "" && f.SHA256 != digest {
		w.WriteHeader(422)
		return
	}
	if file.Sync() != nil || file.Close() != nil {
		w.WriteHeader(500)
		return
	}
	if !allowed() || q.Context().Err() != nil || !r.a.validInbox() {
		w.WriteHeader(403)
		return
	}
	r.mu.Lock()
	if r.current != u || u.ctx.Err() != nil {
		r.mu.Unlock()
		w.WriteHeader(403)
		return
	}
	u.offer.Files[index].SHA256 = digest
	u.paths[index] = path
	u.remaining--
	success = true
	last := u.remaining == 0
	if last {
		r.current = nil
		u.timer.Stop()
	}
	r.mu.Unlock()
	if last {
		u.cancel()
		r.a.cfg.Received(Receipt{Offer: u.offer, Paths: u.paths})
	}
	w.WriteHeader(200)
}

// Resetting the inactivity timer must never extend the session deadline.
func (r *receiver) startUploadLocked(u *upload) {
	u.ctx, u.cancel = context.WithTimeout(r.ctx, 8*time.Hour)
	context.AfterFunc(u.ctx, func() { r.abort(u) })
	r.current = u
	u.timer = time.AfterFunc(90*time.Second, func() { r.abort(u) })
}
