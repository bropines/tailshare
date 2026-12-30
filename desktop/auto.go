package main

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
)

// Auto is a second path to an already paired tailnet peer. Both listeners
// feed one engine, so a change of path does not discard offers or chunks.
type autoLAN struct {
	s       *guiSession
	a       *lan.Adapter
	ctx     context.Context
	stop    context.CancelFunc
	mu      sync.RWMutex
	routes  map[string]string
	slow    map[string]slowRoute
	last    map[string]string
	changed chan struct{}
	dialLAN func(context.Context, string) (net.Conn, error)
	dialTS  func(context.Context, string) (net.Conn, error)
}

type autoConn struct {
	owner *autoLAN
	net.Conn
	stop func() bool
	id   string
}

func (c *autoConn) Close() error { c.stop(); return c.Conn.Close() }
func (r *autoLAN) wrap(c net.Conn) *autoConn {
	return &autoConn{owner: r, Conn: c, stop: context.AfterFunc(r.ctx, func() { c.Close() })}
}
func (r *autoLAN) known(ctx context.Context, id string) error {
	if !validPin(r.s.pins.get(id)) {
		return tailshare.ErrUntrusted
	}
	if r.ctx.Err() != nil {
		return net.ErrClosed
	}
	st, err := r.s.network.status(ctx)
	if err != nil {
		return err
	}
	_, err = peer(st, id)
	return err
}
func (r *autoLAN) lookup(fp string) string {
	if !validPin(fp) {
		return ""
	}
	p := r.s.pins
	p.mu.RLock()
	defer p.mu.RUnlock()
	id := ""
	for k, v := range p.pins {
		if v == fp {
			if id != "" {
				return ""
			}
			id = k
		}
	}
	return id
}

// Fixed-size selector before TLS on the auto-only LAN listener. It is
// untrusted, just like the fingerprint in UDP discovery. The SDK requires
// proof of possession of the selected key before reading any HTTP request.
const selector = "TS-AUTO1 "

func (r *autoLAN) identify(ctx context.Context, c net.Conn) (string, error) {
	l, ok := c.(*autoConn)
	if !ok {
		return r.s.network.identify(ctx, c)
	}
	if _, err := r.a.Identify(ctx, c); err != nil {
		return "", err
	}
	if l.id == "" {
		var buf [len(selector) + 64]byte
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(c, buf[:]); err != nil {
			return "", err
		}
		c.SetReadDeadline(time.Now().Add(15 * time.Second))
		if string(buf[:len(selector)]) != selector {
			return "", errors.New("invalid LAN selector")
		}
		l.id = r.lookup(string(buf[len(selector):]))
	}
	return l.id, r.known(ctx, l.id)
}
func (r *autoLAN) reuse(ctx context.Context, id string, c net.Conn) error {
	if l, ok := c.(*autoConn); ok {
		if l.id != id {
			return tailshare.ErrUntrusted
		}
		return r.known(ctx, id)
	}
	return r.s.network.validateReuse(ctx, id, c)
}

type probeAddress struct{}

func (r *autoLAN) route(id string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.ctx.Err() != nil {
		return ""
	}
	return r.routes[id]
}
func (r *autoLAN) dial(ctx context.Context, id string) (net.Conn, error) {
	addr, probe := ctx.Value(probeAddress{}).(string)
	if !probe {
		addr = r.route(id)
	}
	if addr != "" {
		if err := r.known(ctx, id); err == nil {
			short, done := context.WithTimeout(ctx, 1500*time.Millisecond)
			raw, err := r.dialLAN(short, addr)
			if err == nil {
				c := r.wrap(raw)
				c.id = id
				deadline, _ := short.Deadline()
				c.SetWriteDeadline(deadline)
				_, err = io.WriteString(c, selector+r.s.fp)
				if err == nil && short.Err() == nil && r.ctx.Err() == nil {
					done()
					return c, nil
				}
				c.Close()
			}
			done()
		}
		if probe {
			return nil, net.ErrClosed
		}
		r.mu.Lock()
		if r.routes[id] == addr {
			delete(r.routes, id)
			r.notify()
		}
		r.mu.Unlock()
	}
	return r.dialTS(ctx, id)
}

// Never promote an advertisement directly. Probe does an authenticated
// hello on this address only, without falling back through Tailscale.
func (r *autoLAN) scan() {
	found, err := r.a.Discover(r.ctx)
	if err != nil {
		found = nil
	}
	r.verify(found)
}

type slowRoute struct {
	address string
	strikes int
}

// Compare authenticated hello times only after a sluggish LAN handshake.
// Two consecutive decisive wins are needed to prefer the overlay.
func routeSample(prev slowRoute, addr string, local, overlay time.Duration) slowRoute {
	if overlay <= 0 || local < 50*time.Millisecond || overlay*2 >= local {
		return slowRoute{}
	}
	if prev.address != addr {
		prev = slowRoute{address: addr}
	}
	prev.strikes = min(prev.strikes+1, 2)
	return prev
}
func (r *autoLAN) verify(found []lan.Peer) {
	slow := map[string]slowRoute{}
	r.mu.RLock()
	previous := r.slow
	r.mu.RUnlock()
	seen := map[string]bool{}
	next := map[string]string{}
	ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
	defer cancel()
	for _, p := range found {
		id := r.lookup(p.Fingerprint)
		if id == "" || !r.a.ValidPeer(p.ID) || seen[id] {
			continue
		}
		seen[id] = true
		start := time.Now()
		check, stop := context.WithTimeout(context.WithValue(ctx, probeAddress{}, p.ID), 1500*time.Millisecond)
		err := r.s.engine.Probe(check, id)
		stop()
		if err == nil {
			local := time.Since(start)
			if !r.s.prefs.Eco && local >= 50*time.Millisecond {
				// Empty explicit probe address skips the LAN route even if one is active.
				check, stop := context.WithTimeout(context.WithValue(ctx, probeAddress{}, ""), local/2)
				begin := time.Now()
				err := r.s.engine.Probe(check, id)
				elapsed := time.Since(begin)
				stop()
				if err == nil {
					slow[id] = routeSample(previous[id], p.ID, local, elapsed)
					if slow[id].strikes >= 2 {
						continue
					}
				}
			}
			next[id] = p.ID
		}
	}
	r.mu.Lock()
	changed := !maps.Equal(r.routes, next)
	r.slow = slow
	r.routes = next
	r.mu.Unlock()
	if changed {
		r.notify()
	}
}
func (r *autoLAN) watch() {
	defer r.notify()
	go func() {
		if err := r.a.Respond(r.ctx, r.s.name, r.s.fp); err != nil {
			r.stop()
		}
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		r.scan()
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
		}
	}
}

type accepted struct {
	c   net.Conn
	err error
}
type dualListener struct {
	net.Listener
	cancel context.CancelFunc
	ctx    context.Context
	in     chan accepted
}

func (d *dualListener) Accept() (net.Conn, error) {
	select {
	case <-d.ctx.Done():
		return nil, net.ErrClosed
	case v := <-d.in:
		return v.c, v.err
	}
}
func (d *dualListener) Close() error { d.cancel(); return d.Listener.Close() }
func newDual(ctx context.Context, ts net.Listener) *dualListener {
	ctx, cancel := context.WithCancel(ctx)
	d := &dualListener{ts, cancel, ctx, make(chan accepted)}
	context.AfterFunc(ctx, func() { ts.Close() })
	go d.pump(ts, nil)
	return d
}
func (d *dualListener) pump(l net.Listener, r *autoLAN) {
	if r != nil {
		defer r.stop()
		defer l.Close()
		context.AfterFunc(r.ctx, func() { l.Close() })
	}
	for {
		c, err := l.Accept()
		if r != nil {
			if err != nil {
				return
			}
			c = r.wrap(c)
		}
		select {
		case d.in <- accepted{c, err}:
		case <-d.ctx.Done():
			if c != nil {
				c.Close()
			}
			return
		}
		if err != nil {
			return
		}
	}
}

// Rebinding the optional listener must never restart the transfer engine.
// A new generation gets a new context, empty route cache and fresh sockets.
type autoMode struct {
	transport func(context.Context, string) (net.Conn, error)
	s         *guiSession
	networkID string
	selected  string
	active    atomic.Pointer[autoLAN]
	changed   chan struct{}
}

func (m *autoMode) current() *autoLAN {
	r := m.active.Load()
	if r == nil || r.ctx.Err() != nil {
		return nil
	}
	return r
}
func (m *autoMode) address() string {
	if r := m.current(); r != nil {
		return strings.TrimPrefix(r.a.ID(), "lan:")
	}
	return ""
}
func (m *autoMode) route(id string) string {
	if r := m.current(); r != nil {
		return r.route(id)
	}
	return ""
}
func (m *autoMode) actual(id string, out bool) string {
	if r := m.current(); r != nil {
		return r.actual(id, out)
	}
	return "Tailscale"
}
func (m *autoMode) record(id string, c net.Conn, out bool) {
	if r := m.current(); r != nil {
		r.record(id, c, out)
	}
}
func (m *autoMode) dial(ctx context.Context, id string) (net.Conn, error) {
	if r := m.current(); r != nil {
		return r.dial(ctx, id)
	}
	if ctx.Value(probeAddress{}) != nil {
		return nil, net.ErrClosed
	}
	return m.overlay(ctx, id)
}
func (m *autoMode) identify(ctx context.Context, c net.Conn) (string, error) {
	if l, ok := c.(*autoConn); ok {
		if r := m.current(); r != nil && l.owner == r {
			return r.identify(ctx, c)
		}
		return "", net.ErrClosed
	}
	return m.s.network.identify(ctx, c)
}
func (m *autoMode) reuse(ctx context.Context, id string, c net.Conn) error {
	if l, ok := c.(*autoConn); ok {
		if r := m.current(); r != nil && l.owner == r {
			return r.reuse(ctx, id, c)
		}
		return net.ErrClosed
	}
	return m.s.network.validateReuse(ctx, id, c)
}

func approvedAddress(ids map[string]string, expected, prefer string) string {
	if expected == "" {
		return ""
	}
	if ids[prefer] == expected {
		return prefer
	}
	var matches []string
	for ip, id := range ids {
		if id == expected {
			matches = append(matches, ip)
		}
	}
	slices.Sort(matches)
	if len(matches) == 0 {
		return ""
	}
	return matches[0]
}
func (m *autoMode) watch(d *dualListener) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	defer func() {
		if r := m.current(); r != nil {
			r.stop()
		}
	}()
	for {
		addr := m.selected
		if m.networkID != "" {
			addr = approvedAddress(trustedCandidates(), m.networkID, m.address())
		}
		adapter, err := lan.Open(addr)
		r := m.current()
		if err == nil {
			if _, e := m.s.network.status(d.ctx); e != nil {
				err = e
			}
		}
		if r != nil && (err != nil || *adapter != *r.a) {
			r.stop()
			r = nil
		}
		if r == nil && m.networkID == "" && (m.active.Load() != nil || err != nil) {
			select {
			case m.changed <- struct{}{}:
			default:
			}
			return
		}
		if r == nil && err == nil {
			l, e := adapter.Listen()
			if e != nil {
				select {
				case m.changed <- struct{}{}:
				default:
				}
				if m.networkID == "" {
					return
				}
			} else {
				child, stop := context.WithCancel(d.ctx)
				r = &autoLAN{s: m.s, a: adapter, ctx: child, stop: stop, dialTS: m.overlay, dialLAN: adapter.Dial, changed: m.changed, last: map[string]string{}}
				m.active.Store(r)
				go d.pump(l, r)
				go r.watch()
				r.notify()
			}
		}
		select {
		case <-d.ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Only offer Auto for physical-looking broadcast interfaces. Manual LAN
// remains available for explicitly selected virtual networks.
func virtualName(name string) bool {
	name = strings.ToLower(name)
	virtual := false
	for _, v := range []string{"vethernet", "hyper-v", "wsl", "docker", "veth", "vmnet", "vbox", "virbr", "br-", "tailscale", "utun", "bridge", "tun", "tap", "virtual"} {
		if strings.Contains(name, v) {
			virtual = true
			break
		}
	}
	return virtual
}
func autoAddresses(allowed map[string]string) []string {
	var ips []string

	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		name := strings.ToLower(i.Name)
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagBroadcast == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		if virtualName(name) {
			continue
		}
		addrs, _ := i.Addrs()
		for _, addr := range addrs {
			p, err := netip.ParsePrefix(addr.String())
			if err == nil {
				if _, err = lan.FromPrefix(p); err == nil && (!persistentAuto || allowed[p.Addr().String()] != "") {
					ips = append(ips, p.Addr().String())
				}
			}
		}
	}
	return ips
}
func (r *autoLAN) notify() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}
func direction(id string, out bool) string {
	if out {
		return ">" + id
	}
	return "<" + id
}
func (r *autoLAN) record(id string, c net.Conn, out bool) {
	path := "Tailscale"
	if _, ok := c.(*autoConn); ok {
		path = "LAN"
	}
	r.mu.Lock()
	r.last[direction(id, out)] = path
	r.mu.Unlock()
}
func (r *autoLAN) actual(id string, out bool) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.last[direction(id, out)]
}

func (m *autoMode) overlay(ctx context.Context, id string) (net.Conn, error) {
	if m.transport != nil {
		return m.transport(ctx, id)
	}
	return m.s.network.dial(ctx, id)
}
