package daemon

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
)

// Role is granted to a local IPC certificate only, never inferred from pairing.
type Role uint8

const (
	Observe Role = iota + 1
	Control
	// Agent can only use the separately enabled extension protocol.
	Agent
)

// Access uses a distinct IPC server identity and pinned local client leaf
// fingerprints. Store client keys separately from the transfer profile.
type Access struct {
	// ServeAgent enables the separate extension channel. The principal is
	// the authenticated IPC certificate fingerprint. Observe and Control
	// never reach this callback. It must honor cancellation and own no
	// connection or operation past its return.
	ServeAgent func(ctx context.Context, principal string, conn net.Conn) error
	// SessionInfo advertises the capabilities of this authenticated role.
	SessionInfo bool
	// IdempotentEnqueue accepts an optional durable operation ID from a
	// controller. Open must issue unique, single-use selections.
	IdempotentEnqueue bool
	// AllowObservers permits read-only attachments alongside a controller.
	AllowObservers bool
	Certificate    tls.Certificate
	Clients        map[string]Role
}

const (
	agentProtocol      = "tailshare-agent/1"
	protocol           = "tailshare-local/1"
	maxHandshakes      = 16
	maxSessions        = 16
	maxObserversPerPin = 2
)

type authority struct {
	sessionInfo, idempotentEnqueue bool
	allowObservers                 bool
	serveAgent                     func(context.Context, string, net.Conn) error
	mu                             sync.Mutex
	identity                       tls.Certificate
	grants                         map[string]Role
	sessions                       map[*session]bool
	slots                          chan struct{}
}
type session struct {
	role   Role
	pin    string
	cancel context.CancelFunc
	raw    net.Conn
}

func newAuthority(c Config) (*authority, error) {
	if c.Engine.Pin == nil {
		return nil, ts.ErrUntrusted
	}
	forbidden := map[string]bool{ts.Fingerprint(c.Engine.Certificate): true}
	for _, peer := range c.Peers {
		forbidden[c.Engine.Pin(peer)] = true
	}
	return makeAuthority(c.IPC, forbidden)
}

func makeAuthority(cfg *Access, forbidden map[string]bool) (*authority, error) {
	server := ts.Fingerprint(cfg.Certificate)
	if server == "" || cfg.Certificate.PrivateKey == nil || len(cfg.Clients) == 0 || len(cfg.Clients) > 64 || forbidden[server] {
		return nil, ts.ErrUntrusted
	}
	a := &authority{serveAgent: cfg.ServeAgent, sessionInfo: cfg.SessionInfo, idempotentEnqueue: cfg.IdempotentEnqueue, allowObservers: cfg.AllowObservers, identity: cfg.Certificate, grants: map[string]Role{}, sessions: map[*session]bool{}, slots: make(chan struct{}, maxHandshakes)}
	for pin, role := range cfg.Clients {
		if !validPin(pin) || forbidden[pin] || pin == server || role != Control && role != Observe && (role != Agent || cfg.ServeAgent == nil) {
			return nil, ts.ErrUntrusted
		}
		a.grants[pin] = role
	}
	return a, nil
}
func validPin(pin string) bool {
	b, err := hex.DecodeString(pin)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == pin
}
func remote(cs tls.ConnectionState) string {
	if (cs.NegotiatedProtocol != protocol && cs.NegotiatedProtocol != agentProtocol) || len(cs.PeerCertificates) != 1 {
		return ""
	}
	c := cs.PeerCertificates[0]
	if now := time.Now(); now.Before(c.NotBefore) || !now.Before(c.NotAfter) {
		return ""
	}
	h := sha256.Sum256(c.Raw)
	return hex.EncodeToString(h[:])
}
func config(cert tls.Certificate, verify func(tls.ConnectionState) error) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{protocol}, MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true, VerifyConnection: verify}
}
func (a *authority) accept(ctx context.Context, conn net.Conn, cancel context.CancelFunc) (*localConn, Role, func(), error) {
	select {
	case a.slots <- struct{}{}:
	default:
		return nil, 0, nil, ts.ErrBusy
	}
	// A connected observer no longer consumes the handshake budget.
	defer func() { <-a.slots }()
	s := &session{raw: conn, cancel: cancel}
	release := func() {
		a.mu.Lock()
		delete(a.sessions, s)
		a.mu.Unlock()
	}
	cfg := config(a.identity, func(cs tls.ConnectionState) error {
		pin := remote(cs)
		a.mu.Lock()
		defer a.mu.Unlock()
		if role, ok := a.grants[pin]; !ok || (role == Agent) != (cs.NegotiatedProtocol == agentProtocol) {
			return ts.ErrUntrusted
		}
		s.pin = pin
		return nil
	})
	if a.serveAgent != nil {
		cfg.NextProtos = append(cfg.NextProtos, agentProtocol)
	}
	cfg.ClientAuth = tls.RequireAnyClientCert
	secure := tls.Server(conn, cfg)
	handshake, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if err := secure.HandshakeContext(handshake); err != nil {
		release()
		return nil, 0, nil, err
	}
	displaced, err := a.admit(s)
	if err != nil {
		return nil, 0, nil, err
	}
	if displaced != nil {
		displaced.cancel()
		displaced.raw.Close()
	}
	expire := context.AfterFunc(handshake, func() { conn.Close() })
	_, err = secure.Write([]byte{1})
	if !expire() || err != nil {
		release()
		return nil, 0, nil, ts.ErrUntrusted
	}
	return &localConn{secure, conn, s.pin}, s.role, release, nil
}

// admit checks the grant again after TLS verification in case of revocation.
// In exclusive mode a verified controller can replace a read-only session,
// but another controller can never evict it. Close sockets outside the lock.
func (a *authority) admit(s *session) (*session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	role, ok := a.grants[s.pin]
	if !ok {
		return nil, ts.ErrUntrusted
	}
	var displaced *session
	observers, samePin, agents := 0, 0, 0
	for connected := range a.sessions {
		if connected.role == Agent {
			agents++
			if connected.pin == s.pin {
				return nil, ts.ErrBusy
			}
			continue
		}
		if role == Agent {
			continue
		}
		if connected.role == Control {
			if role == Control || !a.allowObservers {
				return nil, ts.ErrBusy
			}
			continue
		}
		observers++
		if connected.pin == s.pin {
			samePin++
		}
		if !a.allowObservers {
			if role == Observe {
				return nil, ts.ErrBusy
			}
			displaced = connected
		}
	}
	// Agent sessions share the non-controller budget and do not change
	// controller/observer exclusivity. Reserve capacity for both.
	if role == Agent && (agents >= 4 || len(a.sessions) >= maxSessions-2) {
		return nil, ts.ErrBusy
	}
	// Always leave room for the sole controller.
	if role == Observe && (observers+agents >= maxSessions-1 || samePin >= maxObserversPerPin) {
		return nil, ts.ErrBusy
	}
	delete(a.sessions, displaced)
	s.role = role
	a.sessions[s] = true
	return displaced, nil
}

// Close the underlying private channel promptly even if a reader stops draining.
type localConn struct {
	*tls.Conn
	raw net.Conn
	pin string
}

func (c *localConn) Close() error { return c.raw.Close() }

// Authenticate connects to a pinned daemon over a private OS pipe/socket.
// A successful return includes a positive encrypted admission reply.
func Authenticate(ctx context.Context, conn net.Conn, identity tls.Certificate, serverPin string) (net.Conn, error) {
	return authenticate(ctx, conn, identity, serverPin, protocol)
}

// AuthenticateAgent requests only the extension protocol. There is no
// fallback to regular IPC, even for an otherwise valid controller key.
func AuthenticateAgent(ctx context.Context, conn net.Conn, identity tls.Certificate, serverPin string) (net.Conn, error) {
	return authenticate(ctx, conn, identity, serverPin, agentProtocol)
}

func authenticate(ctx context.Context, conn net.Conn, identity tls.Certificate, serverPin, alpn string) (net.Conn, error) {
	if conn == nil {
		return nil, ts.ErrProtocol
	}
	if !localAddress(conn.LocalAddr()) || !localAddress(conn.RemoteAddr()) || !validPin(serverPin) || identity.PrivateKey == nil || ts.Fingerprint(identity) == "" || serverPin == ts.Fingerprint(identity) {
		conn.Close()
		return nil, ts.ErrUntrusted
	}
	cfg := config(identity, func(cs tls.ConnectionState) error {
		if cs.NegotiatedProtocol != alpn || remote(cs) != serverPin {
			return ts.ErrUntrusted
		}
		return nil
	})
	// Local IPC has no DNS name or public CA. VerifyConnection enforces the
	// exact server leaf, validity interval and distinct IPC ALPN above.
	cfg.NextProtos = []string{alpn}
	cfg.InsecureSkipVerify = true
	c := tls.Client(conn, cfg)
	handshake, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if err := c.HandshakeContext(handshake); err != nil {
		conn.Close()
		return nil, err
	}
	expire := context.AfterFunc(handshake, func() { conn.Close() })
	var grant [1]byte
	_, err := io.ReadFull(c, grant[:])
	if !expire() || err != nil || grant[0] != 1 {
		conn.Close()
		return nil, ts.ErrUntrusted
	}
	return &localConn{c, conn, serverPin}, nil
}

// Revoke removes a grant for this service lifetime and closes its sessions.
// Persist the change in the host's grants before constructing the next service.
// Already accepted durable jobs have independent lifetimes.
func (s *Service) Revoke(pin string) {
	a := s.auth
	if a == nil {
		return
	}
	a.mu.Lock()
	delete(a.grants, pin)
	var revoked []*session
	for client := range a.sessions {
		if client.pin == pin {
			revoked = append(revoked, client)
		}
	}
	a.mu.Unlock()
	for _, client := range revoked {
		client.cancel()
		client.raw.Close()
	}
}
