package core

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrClosed    = errors.New("tailshare closed")
	ErrUntrusted = errors.New("untrusted peer")
	ErrOffer     = errors.New("unknown or inactive offer")
	ErrLink      = errors.New("invalid link")
	ErrRejected  = errors.New("rejected")
	ErrExpired   = errors.New("expired")
	ErrBusy      = errors.New("busy")
	ErrProtocol  = errors.New("unexpected protocol response")
)

const maxLink = 16 << 10
const maxText = 64 << 10
const ioTimeout = 10 * time.Second

type offer struct {
	session   *reception
	pin       string
	localID   string // generated here, never supplied by a remote device
	peer      string
	meta      message
	abort     func()
	cancelled bool
	discard   bool // only the local receiver can request deletion
	decision  chan bool
	accepted  bool
	timer     *time.Timer
}
type Engine struct {
	syncIncoming  int // keep independent slots for regular transfers and control
	syncHandler   func(context.Context, string, string, net.Conn) error
	writeGrant    *writeGrant // protected by mu
	writeActive   bool
	writeSending  bool
	pub           publication
	fastBuffers   uploadSlots
	uploads       uploadSlots // file chunks
	streamUploads uploadSlots // one-pass streams, from offer through receipt

	windows   streamWindows
	receiving int
	manifests chan struct{}
	speed     governor
	completed map[string]receipt
	cfg       Config
	ctx       context.Context
	stop      context.CancelFunc
	mu        sync.Mutex
	listener  net.Listener

	finalizers sync.WaitGroup
	pending    map[string]*offer
	seen       map[string]time.Time
}

func New(cfg Config) (*Engine, error) {
	if cfg.Event == nil || cfg.Pin == nil || cfg.Identify == nil || cfg.Dial == nil || Fingerprint(cfg.Certificate) == "" || cfg.Certificate.PrivateKey == nil {
		return nil, errors.New("incomplete tailshare configuration")
	}
	if cfg.BatchHashWorkers < 0 || cfg.BatchHashWorkers > 4 {
		return nil, errors.New("BatchHashWorkers must be between 0 and 4")
	}
	if cfg.MaxStreams == 0 {
		cfg.MaxStreams = StreamLimit
	}
	if cfg.MaxStreams < 1 || cfg.MaxStreams > StreamLimit {
		return nil, errors.New("MaxStreams must be between 1 and 32")
	}
	if cfg.LowPower {
		cfg.MaxStreams = min(cfg.MaxStreams, 2)
	}
	if cfg.OfferTTL == 0 {
		cfg.OfferTTL = time.Minute
	}
	if cfg.OfferTTL < 0 || cfg.OfferTTL > time.Minute {
		return nil, errors.New("invalid offer lifetime")
	}
	if err := prepareStorage(&cfg); err != nil {
		return nil, err
	}
	if err := prepareReceipts(&cfg); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Engine{manifests: make(chan struct{}, 2), completed: make(map[string]receipt), cfg: cfg, ctx: ctx, stop: stop, pending: make(map[string]*offer), seen: make(map[string]time.Time)}, nil
}

// Close stops listening and cancels outstanding calls. The engine cannot restart.
// Each outstanding incoming offer emits cancelled before Close returns.
// Close waits for chunk receivers to finish writing recovery data. Call it
// outside host callbacks and without locks required by those callbacks.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer func() { e.mu.Unlock(); e.finalizers.Wait() }()
	e.stop()
	e.stopDriveWritesLocked()
	for id, o := range e.pending {
		e.expireLocked(id, o, "cancelled")
	}
	if e.listener != nil {
		err := e.listener.Close()
		e.listener = nil
		return err
	}
	return nil
}

func validLink(s string) bool {
	if len(s) > maxLink || strings.ContainsAny(s, "\"<>") || !utf8.ValidString(s) || strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || r == '\\' || unicode.Is(unicode.Cf, r)
	}) >= 0 {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "tg" || u.Scheme == "spotify" || u.Scheme == "discord" || u.Scheme == "steam" || u.Scheme == "zoommtg") && u.Hostname() != "" && u.User == nil
}

func (e *Engine) decide(id string, accept bool, indices []int, basis *os.File) error {
	var cancelled *offer
	e.mu.Lock()
	defer func() {
		e.mu.Unlock()
		if cancelled != nil {
			e.cfg.Event(cancelled.event("cancelled"))
		}
	}()
	for wireID, o := range e.pending {
		if o.localID != id || o.accepted || e.ctx.Err() != nil {
			continue
		}
		if basis != nil && (!o.meta.sparse || o.meta.Kind == "batch" || o.meta.Total == 0) {
			return ErrOffer
		}
		var subset message
		if indices != nil {
			var err error
			subset, err = selected(o.meta, indices)
			if err != nil {
				return err
			}
			original := o.meta.access(o.peer, o.pin, false)
			subset.original = &original
		}
		allowed := !accept || e.checkLocked(o)
		if e.pending[wireID] != o || o.accepted || e.ctx.Err() != nil {
			return ErrOffer
		}
		// A timer which has already fired owns the transition to expired.
		if !o.timer.Stop() {
			return ErrOffer
		}
		if !allowed {
			delete(e.pending, wireID)
			o.decision <- false
			cancelled = o
			return ErrRejected
		}
		if accept {
			if indices != nil {
				o.meta = subset
			}
			o.accepted = true
			if e.cfg.NotifyDecision {
				e.cfg.Event(o.event("accepted"))
			}
			if o.meta.Chunks {
				e.startReception(o, basis)
			} else {
				o.timer = time.AfterFunc(2*ioTimeout, func() { e.expire(wireID, o, "expired") })
			}
		} else {
			delete(e.pending, wireID)
			if e.cfg.NotifyDecision {
				e.cfg.Event(o.event("rejected"))
			}
		}
		o.decision <- accept
		return nil
	}
	return ErrOffer
}
func (e *Engine) Accept(id string) error { return e.decide(id, true, nil, nil) }
func (e *Engine) Reject(id string) error { return e.decide(id, false, nil, nil) }

func (e *Engine) expire(id string, o *offer, kind string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expireLocked(id, o, kind)
}

func (e *Engine) expireLocked(id string, o *offer, kind string) {
	if e.pending[id] != o {
		return
	}
	delete(e.pending, id)
	if o.abort != nil {
		o.abort()
	}
	o.timer.Stop()
	if !o.accepted {
		close(o.decision)
	}
	if o.session != nil {
		o.session.eventMu.Lock()
		defer o.session.eventMu.Unlock()
	}
	e.cfg.Event(o.event(kind))
}

func (e *Engine) propose(peer, id string, size int) (*offer, error) {
	return e.proposeMessage(peer, message{Kind: "link", ID: id, Size: size})
}

func (o *offer) event(kind string) Event {
	m := o.meta
	return Event{Count: len(m.Entries), Type: kind, PeerID: o.peer, ID: o.localID, Size: m.Size, Total: m.Total, Name: m.Name, MIME: m.MIME, Kind: m.Kind}
}

func (e *Engine) proposeMessage(peer string, m message) (*offer, error) {
	id := m.ID
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != 16 || id != strings.ToLower(id) || m.URL != "" || m.Text != "" || m.Offset != 0 {
		return nil, ErrProtocol
	}
	if m.ResumeKey != "" && m.Kind != "file" && m.Kind != "image" {
		return nil, ErrProtocol
	}
	if m.Kind != "batch" && len(m.Entries) > 0 {
		return nil, ErrProtocol
	}
	switch m.Kind {
	case "wifi":
		if !e.cfg.AllowWiFi || m.Chunks || m.Reuse || m.Size != 0 || m.Total != 0 || m.Name != "" || m.MIME != "" || m.SHA256 != "" {
			return nil, ErrProtocol
		}
	case "stream":
		if e.cfg.ConsumeStream == nil || !validStream(m, e.cfg.MaxFileSize) {
			return nil, ErrProtocol
		}
	case "batch":
		n, err := validateBatch(m.Entries, e.cfg.MaxFileSize)
		if err != nil || !m.Chunks || n != m.Total || m.Size != 0 || m.MIME != "" || m.SHA256 != "" || e.cfg.ReceiveDir == "" {
			return nil, ErrProtocol
		}
		m.Name = fmt.Sprintf("%d items", len(m.Entries))
	case "text", "link":
		if m.Chunks || m.Size < 1 || m.Size > maxText || m.Kind == "link" && m.Size > maxLink || m.Name != "" || m.MIME != "" || m.SHA256 != "" {
			return nil, ErrProtocol
		}
		m.Total = int64(m.Size)
	case "file", "image":
		if !validFile(m, e.cfg.MaxFileSize) || e.cfg.ReceiveDir == "" {
			return nil, ErrProtocol
		}
	default:
		return nil, ErrProtocol
	}
	pin := e.cfg.Pin(peer)
	if m.auth != "" && pin != m.auth {
		return nil, ErrUntrusted
	}
	if !e.allowed(m.access(peer, pin, false)) {
		return nil, ErrRejected
	}
	if m.Chunks && e.cfg.ReceiptDir != "" {
		if _, delivered, err := e.lookupReceipt(peer, pin, id); err != nil || delivered {
			return nil, ErrBusy
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	now := time.Now()
	for k, end := range e.seen {
		if !end.After(now) {
			delete(e.seen, k)
		}
	}
	if r, ok := e.completed[id]; ok && r.until.After(now) {
		return nil, ErrBusy
	}
	if len(e.pending) >= 16 || len(e.seen) >= 1024 || !e.seen[id].IsZero() {
		return nil, ErrBusy
	}
	same, streams := 0, 0
	for _, o := range e.pending {
		// A stream stays pending through consumption. Reserve its independent
		// receive capacity before consent, never after the sender starts reading.
		if m.Kind == "stream" && o.meta.Kind == "stream" {
			streams++
			if streams >= e.cfg.MaxStreams {
				return nil, ErrBusy
			}
		}
		if o.peer == peer {
			same++
		}
		if same > 7 || o.meta.ID == id || o.peer == peer && !o.accepted && !o.meta.Chunks && !m.Chunks {
			return nil, ErrBusy
		}
	}
	localID, err := newID()
	if err != nil {
		return nil, err
	}
	o := &offer{pin: e.cfg.Pin(peer), localID: localID, peer: peer, meta: m, decision: make(chan bool, 1)}
	if o.pin != pin {
		return nil, ErrUntrusted
	}
	e.pending[id] = o
	e.seen[id] = now.Add(2 * time.Minute)
	o.timer = time.AfterFunc(e.cfg.OfferTTL, func() { e.expire(id, o, "expired") })
	e.cfg.Event(o.event("offer"))
	return o, nil
}

func (e *Engine) deliver(peer, id, s string) error {
	return e.deliverMessage(peer, id, message{URL: s})
}
func (e *Engine) deliverMessage(peer, id string, m message) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.payloadAllowedLocked(peer, id) {
		return ErrRejected
	}
	o := e.pending[id]
	if e.ctx.Err() != nil || o == nil || o.peer != peer || o.pin != e.cfg.Pin(peer) || !o.accepted {
		return ErrOffer
	}
	event := o.event("received")
	switch o.meta.Kind {
	case "wifi":
		w, err := ParseWiFi([]byte(m.Text))
		if err != nil || m.URL != "" || !e.cfg.AllowWiFi {
			return ErrProtocol
		}
		event.WiFi = &w
	case "link":
		if len(m.URL) != o.meta.Size || m.Text != "" {
			return ErrOffer
		}
		if !validLink(m.URL) {
			return ErrLink
		}
		event.URL = m.URL
	case "text":
		if len(m.Text) != o.meta.Size || m.URL != "" || !validText(m.Text) {
			return ErrOffer
		}
		event.Text = m.Text
	default:
		return ErrOffer
	}
	if !o.timer.Stop() {
		return ErrOffer
	}
	delete(e.pending, id)
	e.cfg.Event(event)
	return nil
}

func (e *Engine) secure(ctx context.Context, c net.Conn, peer string, server bool) (*tls.Conn, error) {
	pin := e.cfg.Pin(peer)
	if peer == "" || len(pin) != 64 || pin == Fingerprint(e.cfg.Certificate) {
		return nil, ErrUntrusted
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{e.cfg.Certificate}, SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 {
				return ErrUntrusted
			}
			cert := cs.PeerCertificates[0]
			now := time.Now()
			if digest(cert.Raw) != pin || now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
				return ErrUntrusted
			}
			return nil
		}}
	var conn *tls.Conn
	if server {
		cfg.ClientAuth = tls.RequireAnyClientCert
		conn = tls.Server(c, cfg)
	} else {
		// The host pins a specific self-signed leaf by stable peer ID, not DNS name.
		cfg.InsecureSkipVerify = true
		conn = tls.Client(c, cfg)
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return conn, nil
}

func newID() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}
