package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/acl"
	"github.com/bropines/tailshare/internal/core"
	"github.com/bropines/tailshare/transport/local/profileacl"
	"github.com/bropines/tailshare/transport/routes"
)

const requestLimit = 131072
const replyCapacity = 1048577

const (
	ok = iota
	invalid
	closed
	initFailure
	busy
)

type peer struct {
	ID      string `json:"id"`
	Pin     string `json:"pin"`
	Address string `json:"address"`
}

type config struct {
	HostExtensions []hostExtension `json:"host_extensions,omitempty"`

	ReceiveStreams bool           `json:"receive_streams,omitempty"`
	ACL            string         `json:"acl,omitempty"`
	Drive          *driveConfig   `json:"drive,omitempty"`
	Network        *networkConfig `json:"network,omitempty"`
	Preset         string         `json:"preset,omitempty"`
	OutboxQuota    int64          `json:"outbox_quota,omitempty"`
	AutoRun        bool           `json:"auto_run,omitempty"`
	Diagnostics    bool           `json:"diagnostics,omitempty"`
	Compression    bool           `json:"compression,omitempty"`
	Adaptive       bool           `json:"adaptive,omitempty"`
	WiFi           bool           `json:"wifi,omitempty"`
	Extensions     []string       `json:"extensions,omitempty"`
	Routes         []routeConfig  `json:"routes,omitempty"`
	Parallel       bool           `json:"parallel,omitempty"`
	QUIC           bool           `json:"quic,omitempty"`
	AllowMetered   bool           `json:"allow_metered,omitempty"`

	Profile string `json:"profile"`
	Listen  string `json:"listen"`
	Peers   []peer `json:"peers,omitempty"`
	Eco     bool   `json:"eco"`
	Streams int    `json:"streams"`
	Quota   int64  `json:"quota"`
	Rate    int64  `json:"rate"`
}

var validField = regexp.MustCompile("^[a-z_]+$")
var validAlias = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

// Decode strictly, including duplicate fields (otherwise {"eco":true,"Eco":false}
// would silently override a host's policy).
func decode(data []byte, target any) bool {
	if !utf8.Valid(data) || len(data) > 131072 {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(target) != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	d = json.NewDecoder(bytes.NewReader(data))
	var check func() bool
	check = func() bool {
		v, err := d.Token()
		if err != nil {
			return false
		}
		if v == json.Delim('{') || v == json.Delim('[') {
			keys := map[string]bool{}
			for d.More() {
				if v == json.Delim('{') {
					k, err := d.Token()
					key, isString := k.(string)
					if err != nil || !isString || keys[key] || !validField.MatchString(key) {
						return false
					}
					keys[key] = true
				}
				if !check() {
					return false
				}
			}
			_, err = d.Token()
			return err == nil
		}
		return v != nil
	}
	return check()
}

func addr(s string) (netip.AddrPort, bool) {
	a, err := netip.ParseAddrPort(s)
	ip := a.Addr()
	return a, err == nil && ip.Zone() == "" && !ip.Is4In6() && (ip.IsLoopback() || ip.IsGlobalUnicast())
}

type instance struct {
	login  *networkLogin
	urgent chan struct{}

	readers sync.Map
	bases   sync.Map
	wake    chan struct{}
	ds      driveState
	policy  *acl.Policy
	dir     string
	pins    map[string]string
	network *networkBackend
	budget  *ts.ResourceBudget
	queue   *ts.Outbox
	paths   map[string]*routes.Selector
	udp     datagrams
	ext     extensionState
	calls   sync.WaitGroup
	slots   chan struct{}

	engine       *ts.Engine
	ctx          context.Context
	stop         context.CancelFunc
	address, pin string
	peers        map[string]netip.AddrPort
	profile, key os.FileInfo
	mu           sync.Mutex
	workers      sync.WaitGroup
	events       chan event
	overflow     bool
	outgoing     map[string]job
	incoming     map[string]bool
}

// The handle, not a Go pointer, crosses the ABI. Keep the profile reserved
// through shutdown. Registry operations do not wait for a worker or poll.
var instances = struct {
	sync.Mutex
	next     uint64
	handles  map[uint64]*instance
	profiles map[os.FileInfo]bool
}{handles: make(map[uint64]*instance), profiles: make(map[os.FileInfo]bool)}

func reserve(st os.FileInfo) bool {
	instances.Lock()
	defer instances.Unlock()
	if len(instances.profiles) >= 32 || instances.next == ^uint64(0) {
		return false
	}
	for profile := range instances.profiles {
		if os.SameFile(st, profile) {
			return false
		}
	}
	instances.profiles[st] = true
	return true
}
func release(st os.FileInfo) {
	instances.Lock()
	delete(instances.profiles, st)
	instances.Unlock()
}
func lookup(h uint64) *instance {
	instances.Lock()
	defer instances.Unlock()
	return instances.handles[h]
}

func privateAt(path string, st os.FileInfo) bool {
	if !st.IsDir() && !st.Mode().IsRegular() {
		return false
	}
	f, err := openSource(path)
	if err != nil {
		return false
	}
	defer f.Close()
	now, err := f.Stat()
	return err == nil && os.SameFile(st, now) && profileacl.Private(f, now)
}

func open(data []byte) (uint64, int) {
	var c config
	if !decode(data, &c) || !filepath.IsAbs(c.Profile) || len(c.Peers) > 256 || c.Streams < 0 || c.Streams > ts.StreamLimit || c.Quota < 0 || c.Rate < 0 || c.Rate > 1<<40 {
		return 0, invalid
	}
	if c.ACL == "" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil || fields["acl"] != nil {
			return 0, invalid
		}
	}
	if c.Listen != "" {
		if _, valid := addr(c.Listen); !valid {
			return 0, invalid
		}
	}
	byIP := map[netip.Addr]string{}
	pins := map[string]string{}
	seen := map[string]bool{}
	addresses := map[string]netip.AddrPort{}
	for _, p := range c.Peers {
		a, valid := addr(p.Address)
		_, err := hex.DecodeString(p.Pin)
		if !valid || !validAlias.MatchString(p.ID) || len(p.Pin) != 64 || strings.ToLower(p.Pin) != p.Pin || err != nil || pins[p.ID] != "" || byIP[a.Addr()] != "" || seen[p.Pin] {
			return 0, invalid
		}
		byIP[a.Addr()] = p.ID
		pins[p.ID] = p.Pin
		seen[p.Pin] = true
		addresses[p.ID] = a
	}
	dir := filepath.Clean(c.Profile)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return 0, initFailure
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || !privateAt(dir, st) {
		return 0, initFailure
	}
	if !reserve(st) {
		return 0, busy
	}
	keep := false
	defer func() {
		if !keep {
			release(st)
		}
	}()
	for _, name := range []string{"identity.pem", "inbox", "receipts", "outbox"} {
		f, err := os.Lstat(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !privateAt(filepath.Join(dir, name), f) {
			return 0, initFailure
		}
		if name == "identity.pem" {
			if !f.Mode().IsRegular() || f.Size() > 65536 {
				return 0, initFailure
			}
		} else if !f.IsDir() {
			return 0, initFailure
		}
	}
	cert, err := ts.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return 0, initFailure
	}
	key, err := os.Lstat(filepath.Join(dir, "identity.pem"))
	if err != nil || !key.Mode().IsRegular() || !privateAt(filepath.Join(dir, "identity.pem"), key) {
		return 0, initFailure
	}
	pin := ts.Fingerprint(cert)
	if seen[pin] {
		return 0, invalid
	}
	s := &instance{peers: addresses, pin: pin, profile: st, key: key, events: make(chan event, 128), outgoing: map[string]job{}, incoming: map[string]bool{}}
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.dir, s.pins = dir, pins
	s.slots = make(chan struct{}, 16)
	s.urgent = make(chan struct{}, 4)
	if c.ACL != "" {
		s.policy, err = acl.Parse([]byte(c.ACL))
		if err != nil {
			s.stop()
			return 0, invalid
		}
	}
	if c.OutboxQuota < 0 || c.AutoRun && c.OutboxQuota == 0 || (c.WiFi || c.Drive != nil) && s.policy == nil {
		s.stop()
		return 0, invalid
	}
	if c.Preset != "" {
		s.budget, err = ts.PresetBudget(c.Preset)
	} else {
		s.budget, err = ts.NewResourceBudget(ts.ResourceLimits{})
	}
	if err != nil || !s.initExtensions(c.Extensions, c.HostExtensions) {
		s.stop()
		return 0, invalid
	}
	defer func() {
		if !keep {
			s.finish()
		}
	}()
	if err := s.setupRoutes(c, cert, byIP); err != nil {
		return 0, invalid
	}
	cfg := ts.Config{
		Resources: s.budget, Diagnostics: c.Diagnostics, AdaptiveBlocks: c.Adaptive, ReceiverFeedback: c.Adaptive, Compression: c.Compression, AllowWiFi: c.WiFi,
		Certificate: cert, ReceiveDir: filepath.Join(dir, "inbox"), ReceiptDir: filepath.Join(dir, "receipts"),
		MaxInboxBytes: c.Quota, MaxStreams: c.Streams, BytesPerSecond: c.Rate, LowPower: c.Eco,
		NotifyDecision: true, Event: s.notify,
		Authorize: func(a ts.AccessRequest) bool {
			if s.policy != nil {
				return s.policy.Allow(a)
			}
			switch a.Kind {
			case "file", "image", "text", "link":
				return true
			}
			return false
		},
		Pin: func(id string) string { return pins[id] },
		Identify: func(ctx context.Context, c net.Conn) (string, error) {
			if s.network != nil {
				return s.network.identify(ctx, c)
			}
			ep, err := netip.ParseAddrPort(c.RemoteAddr().String())
			if err != nil {
				return "", ts.ErrUntrusted
			}
			a := ep.Addr().Unmap()
			if id := byIP[a]; id != "" {
				return id, nil
			}
			return "", ts.ErrUntrusted
		},
		Dial: s.dial, ValidateReuse: s.reuse, OnBlockACK: func(peer string, conn net.Conn, n int64, d time.Duration) {
			if p := s.paths[peer]; p != nil {
				p.OnBlockACK(peer, conn, n, d)
			}
		},
	}
	if c.ReceiveStreams {
		if s.policy == nil {
			return 0, invalid
		}
		cfg.ConsumeStream = s.consume
	}
	if err := s.setupDrive(c, &cfg); err != nil {
		return 0, invalid
	}
	e, err := s.newDriveEngine(c, cfg)
	if err != nil {
		return 0, initFailure
	}
	s.engine = e
	if c.OutboxQuota > 0 {
		s.wake = make(chan struct{}, 1)
		s.queue, err = e.OpenOutbox(filepath.Join(dir, "outbox"), c.OutboxQuota)
		if err != nil {
			return 0, initFailure
		}
	}
	if code := s.initNetwork(c.Network, dir); code != ok {
		s.stop()
		return 0, code
	}
	if c.Listen != "" {
		l, err := s.listenNetwork(c.Listen)
		if err != nil {
			return 0, initFailure
		}
		if s.udp != nil {
			combined, err := s.udp.listen(l, cert, seen)
			if err != nil {
				l.Close()
				return 0, initFailure
			}
			l = combined
		}
		s.address = l.Addr().String()
		s.workers.Go(func() { defer s.stop(); _ = e.Serve(l) })
	}
	if err := s.startDrive(c); err != nil {
		return 0, initFailure
	}
	if c.AutoRun {
		s.workers.Go(s.schedule)
	}
	instances.Lock()
	defer instances.Unlock()
	if instances.next == ^uint64(0) {
		return 0, busy
	}
	instances.next++
	instances.handles[instances.next] = s
	keep = true
	return instances.next, ok
}

func shutdown(h uint64) int {
	instances.Lock()
	s := instances.handles[h]
	delete(instances.handles, h)
	instances.Unlock()
	if s == nil {
		return closed
	}
	s.finish()
	release(s.profile)
	return ok
}

func (s *instance) finish() {
	s.mu.Lock()
	s.stop()
	s.mu.Unlock()
	s.calls.Wait()
	s.closeDrive()
	if s.engine != nil {
		s.engine.Close()
	}
	if s.udp != nil {
		s.udp.close()
	}
	s.closeNetwork()
	s.workers.Wait()
	s.bases.Range(func(k, v any) bool { s.releaseBasis(k.(string)); return true })
}

func (s *instance) safeSource(path string) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, ts.ErrFile
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || os.SameFile(st, s.key) {
		return nil, ts.ErrFile
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, ts.ErrFile
	}
	if !core.PublicTree(filepath.Dir(resolved)) {
		return nil, ts.ErrFile
	}
	// Compare actual parent identities, including case aliases, junctions and
	// symlinks. Nothing under a private profile is an exportable source.
	for parent := filepath.Dir(resolved); ; parent = filepath.Dir(parent) {
		info, err := os.Stat(parent)
		if err != nil || reservedProfile(info) {
			return nil, ts.ErrFile
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	f, err := openSource(resolved)
	if err != nil {
		return nil, ts.ErrFile
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !core.SingleLink(f) || s.networkSecret(opened) {
		f.Close()
		return nil, ts.ErrFile
	}
	return f, nil
}

// Compare identities rather than path strings, including during startup
// before the new profile's identity marker has been created.
func reservedProfile(info os.FileInfo) bool {
	instances.Lock()
	defer instances.Unlock()
	for p := range instances.profiles {
		if os.SameFile(p, info) {
			return true
		}
	}
	return false
}
