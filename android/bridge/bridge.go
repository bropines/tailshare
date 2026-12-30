// SPDX-License-Identifier: AGPL-3.0-only

// Package bridge exposes the TailShare SDK to the foreground Android UI.
package bridge

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/acl"
	"github.com/bropines/tailshare/lan"
)

type peer struct{ ID, IP, FP string }
type route struct {
	local   netip.Addr
	id      string
	lan     *lan.Adapter
	trusted map[string]peer
	byIP    map[netip.Addr]string
}

var vpn = netip.MustParsePrefix("100.64.0.0/10")
var node = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
var pinPattern = regexp.MustCompile("^[0-9a-f]{64}$")

func newRoute(prefix, self, raw, ownFP string) (*route, error) {
	p, err := netip.ParsePrefix(prefix)
	if err != nil {
		return nil, ts.ErrProtocol
	}
	r := &route{local: p.Addr(), id: self, trusted: map[string]peer{}, byIP: map[netip.Addr]string{}}
	if vpn.Contains(p.Addr()) {
		if !node.MatchString(self) {
			return nil, ts.ErrProtocol
		}
	} else {
		r.lan, err = lan.FromPrefix(p)
		if err != nil || r.lan.ID() != self {
			return nil, ts.ErrProtocol
		}
	}
	var peers []peer
	if len(raw) > 100000 || json.Unmarshal([]byte(raw), &peers) != nil || len(peers) > 128 {
		return nil, ts.ErrProtocol
	}
	seen := map[string]bool{}
	for _, v := range peers {
		ip, err := netip.ParseAddr(v.IP)
		if err != nil || ip == p.Addr() || r.byIP[ip] != "" || v.ID == self || r.trusted[v.ID].FP != "" || !pinPattern.MatchString(v.FP) || v.FP == ownFP || seen[v.FP] {
			return nil, ts.ErrUntrusted
		}
		if r.lan != nil {
			if !r.lan.ValidPeer(v.ID) || v.ID != "lan:"+ip.String() {
				return nil, ts.ErrUntrusted
			}
		} else if !vpn.Contains(ip) || !node.MatchString(v.ID) {
			return nil, ts.ErrUntrusted
		}
		seen[v.FP] = true
		r.trusted[v.ID] = v
		r.byIP[ip] = v.ID
	}
	return r, nil
}
func (r *route) dial(ctx context.Context, id string) (net.Conn, error) {
	v, ok := r.trusted[id]
	if !ok {
		return nil, ts.ErrUntrusted
	}
	if r.lan != nil {
		return r.lan.Dial(ctx, id)
	}
	d := net.Dialer{Timeout: 8 * time.Second, LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(r.local, 0))}
	return d.DialContext(ctx, "tcp4", netip.AddrPortFrom(netip.MustParseAddr(v.IP), ts.Port).String())
}
func (r *route) identify(ctx context.Context, c net.Conn) (string, error) {
	remote, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil || r.byIP[remote.Addr()] == "" {
		return "", ts.ErrUntrusted
	}
	return r.byIP[remote.Addr()], ctx.Err()
}

// One session has immutable pins and one source address. Replacing the pair
// list or changing networks closes this engine before another can be started.
type Session struct {
	ctx        context.Context
	stop       context.CancelFunc
	engine     *ts.Engine
	route      *route
	fp         string
	events     chan ts.Event
	eventMu    sync.Mutex
	overflow   chan struct{}
	mu         sync.Mutex
	outgoing   context.CancelFunc
	generation int64
}

func Open(root, prefix, self, pins, policy string, quota, rate, streams int64, eco, compress, prehash, visible bool) (*Session, error) {
	if !filepath.IsAbs(root) || quota < 1<<20 || quota > 8<<40 || rate < 0 || rate > 1<<40 || streams < 0 || streams > 32 {
		return nil, ts.ErrProtocol
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	var auth func(ts.AccessRequest) bool
	if policy != "" {
		p, err := acl.Parse([]byte(policy))
		if err != nil {
			return nil, err
		}
		auth = p.Allow
	}
	cert, err := ts.LoadIdentity(filepath.Join(root, "identity.pem"))
	if err != nil {
		return nil, err
	}
	fp := ts.Fingerprint(cert)
	r, err := newRoute(prefix, self, pins, fp)
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp4", netip.AddrPortFrom(r.local, ts.Port).String())
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Session{ctx: ctx, stop: stop, fp: fp, route: r, events: make(chan ts.Event, 128), overflow: make(chan struct{}, 1)}
	s.engine, err = ts.New(ts.Config{
		Authorize: auth, Certificate: cert, ReceiveDir: filepath.Join(root, "inbox"), MaxInboxBytes: quota, BytesPerSecond: rate, MaxStreams: int(streams), LowPower: eco, Compression: compress, DisableFastFiles: prehash,
		Dial: r.dial, Identify: r.identify, Pin: func(id string) string {
			if ctx.Err() != nil {
				return ""
			}
			return r.trusted[id].FP
		},
		ValidateReuse: func(ctx context.Context, id string, c net.Conn) error {
			v, err := r.identify(ctx, c)
			if err != nil || id != v {
				return ts.ErrUntrusted
			}
			return ctx.Err()
		},
		Event: s.event,
	})
	if err != nil {
		stop()
		l.Close()
		return nil, err
	}
	go func() { _ = s.engine.Serve(l); stop() }()
	go func() { <-ctx.Done(); s.engine.Close() }()
	if visible && r.lan != nil {
		go func() {
			if r.lan.Respond(ctx, "TailShare Android", fp) != nil && ctx.Err() == nil {
				s.event(ts.Event{Type: "discovery-error"})
			}
		}()
	}
	return s, nil
}
func (s *Session) event(e ts.Event) {
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if (e.Type == "progress" || e.Outgoing) && len(s.events) > 32 {
		return
	}
	select {
	case s.events <- e:
		return
	default:
	}
	// A suspended UI cannot drain events. Keep the listener alive and
	// replace a stale offer or progress record before dropping history.
	var pending []ts.Event
	for n := len(s.events); n > 0; n-- {
		select {
		case old := <-s.events:
			if old.Outgoing || old.Type == "progress" || old.Type == "offer" && old.ID == e.ID && e.Type != "offer" {
				continue
			}
			pending = append(pending, old)
		default:
		}
	}
	if len(pending) == cap(s.events) {
		pending = pending[1:]
		select {
		case s.overflow <- struct{}{}:
		default:
		}
	}
	for _, old := range pending {
		s.events <- old
	}
	s.events <- e
}
func (s *Session) Close()              { s.stop(); s.engine.Close() }
func (s *Session) Fingerprint() string { return s.fp }
func encode(v any) (string, error)     { b, err := json.Marshal(v); return string(b), err }
func (s *Session) Next() (string, error) {
	select {
	case <-s.ctx.Done():
		return "", ts.ErrClosed
	case <-s.overflow:
		return encode(ts.Event{Type: "events-overflow"})
	case ev := <-s.events:
		return encode(ev)
	}
}
func (s *Session) Discover() (string, error) {
	if s.route.lan == nil {
		return "", ts.ErrProtocol
	}
	peers, err := s.route.lan.Discover(s.ctx)
	if err != nil {
		return "", err
	}
	if peers == nil {
		peers = []lan.Peer{}
	}
	return encode(peers)
}
func (s *Session) Decide(id, action string) error {
	switch action {
	case "accept":
		return s.engine.Accept(id)
	case "reject":
		return s.engine.Reject(id)
	case "pause":
		return s.engine.Cancel(id)
	case "discard":
		return s.engine.CancelAndDiscard(id)
	}
	return ts.ErrProtocol
}

// Read before asking a document provider for metadata or bytes. Pause
// invalidates pending work even when no SDK transfer has started yet.
func (s *Session) Generation() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generation
}

func (s *Session) start(id string, generation int64, fn func(context.Context) error) error {
	if _, ok := s.route.trusted[id]; !ok {
		return ts.ErrUntrusted
	}
	s.mu.Lock()
	if generation != s.generation || s.ctx.Err() != nil {
		s.mu.Unlock()
		return context.Canceled
	}
	if s.outgoing != nil {
		s.mu.Unlock()
		return ts.ErrBusy
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.outgoing = cancel
	s.mu.Unlock()
	defer func() { cancel(); s.mu.Lock(); s.outgoing = nil; s.mu.Unlock() }()
	return fn(ctx)
}
func (s *Session) Pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	if s.outgoing != nil {
		s.outgoing()
	}
}
func (s *Session) SendText(id, value string, link bool) error {
	return s.start(id, s.Generation(), func(ctx context.Context) error {
		if link {
			return s.engine.SendLink(ctx, id, value)
		}
		return s.engine.SendText(ctx, id, value)
	})
}

// Duplicate the caller's live SAF descriptor, never take ownership of it.
func (s *Session) SendFile(id, name, mime string, fd int64, version string, generation int64) error {
	if fd < 0 || fd > 1<<31-1 || version != "" && !pinPattern.MatchString(version) {
		return ts.ErrFile
	}
	return s.start(id, generation, func(ctx context.Context) error {
		dup, err := syscall.Dup(int(fd))
		if err != nil {
			return err
		}
		syscall.CloseOnExec(dup)
		f := os.NewFile(uintptr(dup), "SAF")
		defer f.Close()
		if version != "" {
			// SHA-256 computed while copying the pipe is a local snapshot
			// version. SDK authentication and final digest checks still apply.
			return s.engine.SendSnapshot(ctx, id, f, name, mime, version)
		}
		return s.engine.SendOpenFile(ctx, id, f, name, mime)
	})
}
func (s *Session) ListDrive(id string) (string, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	rows, err := s.engine.ListDrive(ctx, id)
	if err != nil {
		return "", err
	}
	if rows == nil {
		rows = []ts.DriveEntry{}
	}
	return encode(rows)
}

// SaveToInbox reserves the same space as normal incoming transfers.
func (s *Session) Download(id, key string) (string, error) {
	var path string
	err := s.start(id, s.Generation(), func(ctx context.Context) error {
		remote, err := s.engine.OpenDrive(ctx, key, id)
		if err != nil {
			return err
		}
		path, err = remote.SaveToInbox(ctx)
		return err
	})
	return path, err
}

func ClearPartials(root string) (int64, error) { return ts.ClearPartials(filepath.Join(root, "inbox")) }
