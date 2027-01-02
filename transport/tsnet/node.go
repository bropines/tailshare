// SPDX-License-Identifier: BSD-3-Clause

// Package tsnet provides an optional userspace Tailscale node for TailShare.
// Build with -tags ts_omit_logtail. No node is created by importing this package.
package tsnet

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	ts "github.com/bropines/tailshare"
	"tailscale.com/client/local"
	"tailscale.com/feature/buildfeatures"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/tsaddr"
	"tailscale.com/tsnet"
	"tailscale.com/types/logger"
)

var (
	ErrConfig  = errors.New("invalid or unsafe tsnet configuration")
	ErrConnect = errors.New("Tailscale connection failed")
	hostname   = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
)

type Config struct {
	// Dir is a dedicated private directory. Never share it via Drive or Sync.
	Dir         string
	Hostname    string
	AuthKeyFile string
	Ephemeral   bool
	// Custom controllers require explicit approval. Use an HTTPS origin.
	ControlURL         string
	AllowCustomControl bool
	// LoginURL receives a sensitive short-lived interactive login URL. Do
	// not write it to logs. Leave nil for unattended use.
	LoginURL func(string)
}

type Peer struct {
	ID     string       `json:"id"`
	Name   string       `json:"name"`
	IPs    []netip.Addr `json:"ips"`
	Online bool         `json:"online"`
}

type Status struct {
	Self  Peer   `json:"self"`
	Peers []Peer `json:"peers"`
}

type Node struct {
	server *tsnet.Server
	client *local.Client
	key    os.FileInfo
	root   string
	lock   *os.File
	once   sync.Once
}

func (n *Node) Close() error {
	n.once.Do(func() { _ = n.server.Close(); _ = n.lock.Close() })
	return nil
}

// Suppress tsnet's implicit authentication and server selection from the
// parent environment. A host must not mutate the environment while starting.
func ambient() bool {
	for _, name := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE", "TS_CONTROL_URL", "TSNET_FORCE_LOGIN"} {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

func origin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.String() == "https://"+u.Host && raw == u.String() && !strings.Contains(u.Host, "%")
}

func (c Config) valid() bool {
	return !ambient() && filepath.IsAbs(c.Dir) && filepath.Clean(c.Dir) == c.Dir &&
		(c.Hostname == "" || hostname.MatchString(c.Hostname)) &&
		(c.ControlURL == "" || (c.AllowCustomControl && origin(c.ControlURL))) &&
		(c.AuthKeyFile == "" || filepath.IsAbs(c.AuthKeyFile))
}

func (c Config) login(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || c.LoginURL == nil || u.Scheme != "https" || u.User != nil || len(raw) > 4096 || u.Fragment != "" {
		return false
	}
	if c.ControlURL == "" && u.Host != "login.tailscale.com" {
		return false
	}
	if c.ControlURL != "" && "https://"+u.Host != c.ControlURL {
		return false
	}
	c.LoginURL(raw)
	return true
}

// Open waits for an enrolled node. A nil LoginURL leaves browser login to
// another process (e.g. tailshare-tsnet login using this profile beforehand).
func Open(ctx context.Context, c Config) (*Node, error) {
	if buildfeatures.HasLogTail || !c.valid() {
		return nil, ErrConfig
	}
	return connect(ctx, c)
}

func connect(ctx context.Context, c Config) (*Node, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	lock, err := prepare(c.Dir)
	if err != nil {
		return nil, ErrConfig
	}
	success := false
	defer func() {
		if !success {
			lock.Close()
		}
	}()
	key, st, err := readAuth(c.AuthKeyFile)
	if err != nil {
		return nil, ErrConfig
	}
	// Never reuse a node identity with a different control server.
	dir := filepath.Join(c.Dir, fmt.Sprintf("node-%x", sha256.Sum256([]byte(c.ControlURL))))
	if err = PrivateDir(dir); err != nil {
		return nil, ErrConfig
	}
	if key != "" && c.ControlURL == "" && !strings.HasPrefix(key, "tskey-auth-") {
		return nil, ErrConfig
	}
	if key == "" && c.LoginURL == nil {
		info, err := os.Lstat(filepath.Join(dir, "tailscaled.state"))
		if c.Ephemeral || err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, ErrConfig
		}
	}
	if c.Hostname == "" {
		c.Hostname = "tailshare"
	}
	srv := &tsnet.Server{Dir: dir, Hostname: c.Hostname, ControlURL: c.ControlURL, AuthKey: key, Ephemeral: c.Ephemeral, Logf: logger.Discard, UserLogf: logger.Discard}
	if c.Ephemeral {
		srv.Store = &mem.Store{}
	}
	defer func() {
		if !success {
			_ = srv.Close()
		}
	}()
	lc, err := srv.LocalClient()
	if err != nil {
		return nil, ErrConnect
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if c.LoginURL != nil && key == "" {
		// Obtain the URL from typed status, never from backend log strings.
		ready := make(chan struct{})
		defer func() { cancel(); <-ready }()
		go func() {
			defer close(ready)
			ticker := time.NewTicker(400 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-child.Done():
					return
				case <-ticker.C:
					status, err := lc.StatusWithoutPeers(child)
					if err == nil && status.AuthURL != "" {
						if !c.login(status.AuthURL) {
							cancel()
						}
						return
					}
				}
			}
		}()
	}
	state, err := srv.Up(child)
	if err != nil || state.Self == nil || state.Self.ID == "" {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrConnect
	}
	success = true
	return &Node{server: srv, client: lc, key: st, root: c.Dir, lock: lock}, nil
}

func peer(p *ipnstate.PeerStatus) Peer {
	return Peer{ID: string(p.ID), Name: p.HostName, IPs: slices.Clone(p.TailscaleIPs), Online: p.Online}
}

func (n *Node) Status(ctx context.Context) (Status, error) {
	st, err := n.client.Status(ctx)
	if err != nil || st.Self == nil {
		return Status{}, ErrConnect
	}
	out := Status{Self: peer(st.Self)}
	for _, p := range st.Peer {
		if p != nil && p.ID != "" {
			out.Peers = append(out.Peers, peer(p))
		}
	}
	slices.SortFunc(out.Peers, func(a, b Peer) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// PeerID verifies exact node ownership. A subnet route is insufficient.
func (n *Node) PeerID(ctx context.Context, address string) (string, error) {
	a, err := netip.ParseAddrPort(address)
	if err != nil || !tsaddr.IsTailscaleIP(a.Addr()) || a.Addr().Zone() != "" || a.Addr().Is4In6() || a.Port() == 0 {
		return "", ts.ErrUntrusted
	}
	who, err := n.client.WhoIsProto(ctx, "tcp", address)
	if err != nil || who == nil || who.Node == nil || who.Node.StableID == "" {
		return "", ts.ErrUntrusted
	}
	for _, prefix := range who.Node.Addresses {
		if prefix.IsSingleIP() && prefix.Addr() == a.Addr() {
			return string(who.Node.StableID), nil
		}
	}
	return "", ts.ErrUntrusted
}

func (n *Node) Identify(ctx context.Context, c net.Conn) (string, error) {
	return n.PeerID(ctx, c.RemoteAddr().String())
}

func (n *Node) own(a netip.Addr) bool {
	v4, v6 := n.server.TailscaleIPs()
	return a.IsValid() && (a == v4 || a == v6)
}

// Dial permits direct Tailscale peers only. Verify identity before and after
// dialing, in addition to TailShare's separate mTLS certificate pin.
func (n *Node) Dial(ctx context.Context, id, address string) (net.Conn, error) {
	if owner, err := n.PeerID(ctx, address); err != nil || owner != id {
		return nil, ts.ErrUntrusted
	}
	c, err := n.server.Dial(ctx, "tcp", address)
	if err != nil {
		return nil, ErrConnect
	}
	src, err := netip.ParseAddrPort(c.LocalAddr().String())
	owner, check := n.Identify(ctx, c)
	if err != nil || !n.own(src.Addr()) || check != nil || owner != id || c.RemoteAddr().String() != address {
		c.Close()
		return nil, ts.ErrUntrusted
	}
	return c, nil
}

func (n *Node) Listen(address string) (net.Listener, error) {
	a, err := netip.ParseAddrPort(address)
	if err != nil || !n.own(a.Addr()) {
		return nil, ErrConfig
	}
	return n.server.Listen("tcp", address)
}

// Self omits the tailnet graph when callers need only the local identity.
func (n *Node) Self(ctx context.Context) (Peer, error) {
	st, err := n.client.StatusWithoutPeers(ctx)
	if err != nil || st.Self == nil {
		return Peer{}, ErrConnect
	}
	return peer(st.Self), nil
}
