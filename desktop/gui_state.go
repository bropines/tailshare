package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
)

// Each session owns a single trust store and engine. Manual network changes
// tear down the old session, including its pending decisions and transfers.
type guiSession struct {
	quicDegraded            bool
	inboxLock               *os.File
	prefs                   settings
	dir                     string
	ctx                     context.Context
	stop                    context.CancelFunc
	engine                  *tailshare.Engine
	listener                net.Listener
	pins                    *pinStore
	local                   *lan.Adapter
	auto                    *autoMode
	network                 network
	id, fp, ip, name, inbox string
}

type guiPeer struct {
	id, name        string
	online, trusted bool
}

func (s *guiSession) close() {
	s.stop()
	if s.listener != nil {
		s.listener.Close()
	}
	if s.engine != nil {
		s.engine.Close()
	}
	if s.inboxLock != nil {
		s.inboxLock.Close()
	}
}

// Called off the UI thread. The event sink never waits for the UI, even if a
// common dialog has its own nested message loop or the desktop is locked.
func startSession(ctx context.Context, api localAPI, ip string, listen func(string, string) (net.Listener, error), emit func(tailshare.Event) bool, failed func(error)) (*guiSession, error) {
	return startListedSession(ctx, api, ip, nil, listen, emit, failed)
}

func startListedSession(ctx context.Context, api localAPI, ip string, listed map[string]string, listen func(string, string) (net.Listener, error), emit func(tailshare.Event) bool, failed func(error)) (*guiSession, error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &guiSession{ctx: ctx, stop: cancel, ip: ip}
	ready := false
	defer func() {
		if !ready {
			s.close()
		}
	}()
	var profile string
	var err error
	var cfg tailshare.Config
	if ip == "" || ip == "resume" || strings.HasPrefix(ip, "auto:") {
		timeout, done := context.WithTimeout(ctx, 5*time.Second)
		st, err := api.Status(timeout)
		done()
		if err != nil {
			return nil, err
		}
		var addr netip.Addr
		profile, addr, err = current(st)
		if err != nil {
			return nil, err
		}
		s.network = network{api, profile, addr}
		s.name, s.id = st.Self.HostName, string(st.Self.ID)
		cfg.Dial, cfg.Identify = s.network.dial, s.network.identify
	} else {
		s.local, err = lan.Open(ip)
		if err != nil {
			return nil, err
		}
		profile = lanProfile(ip)
		s.name = "TailShare"
		s.id = s.local.ID()
		cfg.Dial, cfg.Identify = s.local.Dial, s.local.Identify
	}
	dir, err := configDir(profile)
	if err != nil {
		return nil, err
	}
	cfg.Certificate, err = tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return nil, err
	}
	s.fp = tailshare.Fingerprint(cfg.Certificate)
	s.pins, err = openPins(dir)
	if err != nil {
		return nil, err
	}
	s.inboxLock, err = lockInbox(dir)
	if err != nil {
		return nil, err
	}
	s.inbox = filepath.Join(dir, "inbox")
	if err = os.MkdirAll(s.inbox, 0700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(s.inbox); err != nil || !st.IsDir() {
		return nil, errors.New("invalid inbox directory")
	}
	s.dir = dir
	s.prefs, err = loadSettings(dir)
	if err != nil {
		return nil, err
	}
	cfg.MarkFile = markDownload
	cfg.MaxInboxBytes = s.prefs.Quota
	cfg.BytesPerSecond = s.prefs.Rate
	cfg.MaxStreams = s.prefs.Streams
	cfg.LowPower = s.prefs.Eco
	cfg.Compression = s.prefs.Compression
	cfg.DisableFastFiles = s.prefs.Prehash
	cfg.ReceiveDir = s.inbox
	cfg.Pin = s.pins.get
	cfg.Authorize = profileACL(dir)
	cfg.Event = func(e tailshare.Event) {
		if ctx.Err() == nil && !emit(e) && e.Type != "progress" {
			cancel()
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if ip == "resume" {
		ip = ""
		if s.prefs.AutoNetwork != "" {
			ip = "auto:"
		}
		s.ip = ip
	}
	if s.prefs.QUIC && s.local == nil && quicAvailable {
		pool := enableQUIC(s.network, &cfg)
		old := s.stop
		s.stop = func() { old(); pool.Close() }
		tcp := listen
		listen = func(proto, addr string) (net.Listener, error) {
			l, err := tcp(proto, addr)
			if err != nil {
				return nil, err
			}
			wrapped, err := listenPinnedQUIC(l, cfg, s.pins)
			if err != nil {
				s.quicDegraded = true
				return l, nil
			}
			return wrapped, nil
		}
	}
	if addr, ok := strings.CutPrefix(ip, "auto:"); ok {
		approved := s.prefs.AutoNetwork
		if addr != "" {
			currentIDs := trustedCandidates()
			if !slices.Contains(autoAddresses(currentIDs), addr) {
				return nil, errors.New("invalid Auto LAN address")
			}
			approved = currentIDs[addr]
			if persistentAuto && (approved == "" || listed[addr] != approved) {
				return nil, errors.New("unknown Windows network")
			}
		} else if approved == "" {
			return nil, errors.New("no trusted network")
		}
		m := &autoMode{transport: cfg.Dial, s: s, selected: addr, networkID: approved, changed: make(chan struct{}, 1)}
		s.auto = m
		cfg.Dial, cfg.Identify, cfg.ValidateReuse = m.dial, m.identify, m.reuse
		cfg.OnRoute = m.record
		original := listen
		listen = func(proto, addr string) (net.Listener, error) {
			ts, err := original(proto, addr)
			if err != nil {
				return nil, err
			}
			return newDual(ctx, ts), nil
		}
	}
	s.listener, s.engine, err = listenAndOpen(s.network, s.local, listen, cfg)
	if err != nil {
		return nil, err
	}
	l := s.listener
	if persistentAuto && listed != nil && s.local == nil {
		wanted := ""
		if s.auto != nil {
			wanted = s.auto.networkID
			s.ip = "auto:"
		}
		if s.prefs.AutoNetwork != wanted {
			s.prefs.AutoNetwork = wanted
			if err := s.prefs.save(dir); err != nil {
				return nil, err
			}
		}
	}
	ready = true
	if s.auto != nil {
		go s.auto.watch(l.(*dualListener))
	}
	go func() {
		defer l.Close()
		err := s.engine.Serve(l)
		if ctx.Err() == nil {
			if err == nil {
				err = errors.New("listener stopped")
			}
			failed(err)
		}
	}()
	go func() { <-ctx.Done(); s.engine.Close() }()
	return s, nil
}

func (s *guiSession) peers() ([]guiPeer, error) {
	var peers []guiPeer
	if s.local == nil {
		st, err := s.network.status(s.ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range st.Peer {
			if p == nil || p.Expired || p.ID == "" || p.ID == st.Self.ID {
				continue
			}
			id := string(p.ID)
			peers = append(peers, guiPeer{id, p.HostName, p.Online, s.pins.get(id) != ""})
		}
	} else {
		found, err := s.local.Discover(s.ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range found {
			// Discovered names are display hints. Ignore advertised fingerprints.
			peers = append(peers, guiPeer{p.ID, p.Name, true, s.pins.get(p.ID) != ""})
		}
		s.pins.mu.RLock()
		for id := range s.pins.pins {
			if s.local.ValidPeer(id) && !slices.ContainsFunc(peers, func(p guiPeer) bool { return p.id == id }) {
				peers = append(peers, guiPeer{id, id, false, true})
			}
		}
		s.pins.mu.RUnlock()
	}
	slices.SortFunc(peers, func(a, b guiPeer) int {
		if a.trusted != b.trusted {
			if a.trusted {
				return -1
			}
			return 1
		}
		if a.online != b.online {
			if a.online {
				return -1
			}
			return 1
		}
		if a.name == b.name {
			return strings.Compare(a.id, b.id)
		}
		return strings.Compare(a.name, b.name)
	})
	return peers, nil
}

func (s *guiSession) validate(id string) error {
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if s.local != nil {
		if !s.local.ValidPeer(id) {
			return errors.New("адрес недоступен в выбранной локальной сети")
		}
		return nil
	}
	st, err := s.network.status(s.ctx)
	if err != nil {
		return err
	}
	_, err = peer(st, id)
	return err
}

type guiInbox struct {
	waiting, history []tailshare.Event
}

func (b *guiInbox) update(e tailshare.Event) {
	if e.Outgoing {
		return
	}
	switch e.Type {
	case "offer":
		b.waiting = append(b.waiting, e)
	case "progress", "accepted":
		for i, item := range b.waiting {
			if item.ID == e.ID {
				b.waiting[i] = e
				break
			}
		}
	default:
		b.waiting = slices.DeleteFunc(b.waiting, func(item tailshare.Event) bool { return item.ID == e.ID })
		if e.Type == "received" {
			b.history = append([]tailshare.Event{e}, b.history...)
			if len(b.history) > 16 {
				clear(b.history[16:])
				b.history = b.history[:16]
			}
		}
	}
}

// CLI settings can contain exact byte counts. Editing only the stream cap
// must not silently round those values down to whole MiB or KiB.
func parseGUILimits(prefs settings, quotaText, rateText, streamsText string) (settings, error) {
	quota, e1 := strconv.ParseUint(quotaText, 10, 24)
	rate, e2 := strconv.ParseUint(rateText, 10, 31)
	streams, e3 := strconv.ParseUint(streamsText, 10, 8)
	if e1 != nil || e2 != nil || e3 != nil {
		return settings{}, errors.New("Введите целые числа в пределах указанных значений")
	}
	if int64(quota) != prefs.Quota>>20 {
		prefs.Quota = int64(quota) << 20
	}
	if int64(rate) != prefs.Rate>>10 {
		prefs.Rate = int64(rate) << 10
	}
	prefs.Streams = int(streams)
	return prefs, prefs.validate()
}

func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d Б", n)
	}
	v := float64(n)
	for _, unit := range []string{"КиБ", "МиБ", "ГиБ", "ТиБ"} {
		v /= 1024
		if v < 1024 {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
	}
	return fmt.Sprint(n)
}

func cleanLabel(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)
}

// Each QR module occupies an integer number of physical pixels. Keep the
// quiet zone white in both themes and center any remaining margin.
func modulePixels(modules [][]bool, size int) []uint32 {
	if size < len(modules) || len(modules) == 0 {
		return nil
	}
	scale := size / len(modules)
	offset := (size - scale*len(modules)) / 2
	p := make([]uint32, size*size)
	for i := range p {
		p[i] = 0xffffff
	}
	for y, row := range modules {
		for x, dark := range row {
			if dark {
				for dy := range scale {
					i := (offset+y*scale+dy)*size + offset + x*scale
					clear(p[i : i+scale])
				}
			}
		}
	}
	return p
}
