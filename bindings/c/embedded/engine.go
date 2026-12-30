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
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	ts "github.com/bropines/tailshare"
)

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

func private(st os.FileInfo) bool {
	return runtime.GOOS == "windows" || st.Mode().Perm()&0077 == 0
}

func open(data []byte) (uint64, int) {
	var c config
	if !decode(data, &c) || !filepath.IsAbs(c.Profile) || len(c.Peers) > 256 || c.Streams < 0 || c.Streams > ts.StreamLimit || c.Quota < 0 || c.Rate < 0 || c.Rate > 1<<40 {
		return 0, invalid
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
	if err != nil || !st.IsDir() || !private(st) {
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
	for _, name := range []string{"identity.pem", "inbox", "receipts"} {
		f, err := os.Lstat(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !private(f) {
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
	if err != nil || !key.Mode().IsRegular() || !private(key) {
		return 0, initFailure
	}
	pin := ts.Fingerprint(cert)
	if seen[pin] {
		return 0, invalid
	}
	s := &instance{peers: addresses, pin: pin, profile: st, key: key, events: make(chan event, 128), outgoing: map[string]job{}, incoming: map[string]bool{}}
	s.ctx, s.stop = context.WithCancel(context.Background())
	e, err := ts.New(ts.Config{
		Certificate: cert, ReceiveDir: filepath.Join(dir, "inbox"), ReceiptDir: filepath.Join(dir, "receipts"),
		MaxInboxBytes: c.Quota, MaxStreams: c.Streams, BytesPerSecond: c.Rate, LowPower: c.Eco,
		NotifyDecision: true, Event: s.notify,
		Authorize: func(a ts.AccessRequest) bool {
			switch a.Kind {
			case "file", "image", "text", "link":
				return true
			}
			return false
		},
		Pin: func(id string) string { return pins[id] },
		Identify: func(_ context.Context, c net.Conn) (string, error) {
			a := c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
			if id := byIP[a]; id != "" {
				return id, nil
			}
			return "", ts.ErrUntrusted
		},
		Dial: func(ctx context.Context, id string) (net.Conn, error) {
			a := addresses[id]
			if a.Port() == 0 {
				return nil, ts.ErrUntrusted
			}
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", a.String())
		},
		ValidateReuse: func(_ context.Context, id string, c net.Conn) error {
			if addresses[id].String() != c.RemoteAddr().String() {
				return ts.ErrUntrusted
			}
			return nil
		},
	})
	if err != nil {
		s.stop()
		return 0, initFailure
	}
	s.engine = e
	if c.Listen != "" {
		l, err := net.Listen("tcp", c.Listen)
		if err != nil {
			s.stop()
			e.Close()
			return 0, initFailure
		}
		s.address = l.Addr().String()
		s.workers.Go(func() { defer s.stop(); _ = e.Serve(l) })
	}
	instances.Lock()
	defer instances.Unlock()
	if instances.next == ^uint64(0) {
		s.stop()
		e.Close()
		s.workers.Wait()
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
	s.mu.Lock()
	s.stop()
	s.mu.Unlock()
	s.engine.Close()
	s.workers.Wait()
	release(s.profile)
	return ok
}
