package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// CacheProfile manages disk quotas across snapshots and reusable objects.
// Use a dedicated private root in a single process. Do not mix the low-level
// directory APIs with managed subdirectories. Share the pointer, never copy it.
type CacheProfile struct {
	e             *Engine
	root, profile string
	mu            sync.Mutex
	limit         int64
	active        map[string]*cacheReservation
	closed        bool
}

// CacheUsage counts retained block payloads (including CAS manifests).
// Committed is idle payload plus the full reserved capacity of live tiers.
// It excludes snapshot indexes, labels, staging files and filesystem overhead.
type CacheUsage struct {
	Limit, SnapshotBytes, CASBytes, Committed int64
	Pins, Active                              int
}

type cacheReservation struct {
	limit int64
	users int
}

var activeProfiles sync.Map

// OpenCacheProfile creates a lease for a local identity and profile. The
// host provides an absolute private directory, a stable non-secret identifier
// and a positive disk quota. Opening a smaller quota preserves existing pins.
// A profile that is over budget must be cleared or resized before new writes.
func (e *Engine) OpenCacheProfile(root, profile string, limit int64) (*CacheProfile, error) {
	if e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	if !filepath.IsAbs(root) || profile == "" || limit <= 0 || limit > 1<<40 {
		return nil, ErrFile
	}
	if err := privateDir(root); err != nil {
		return nil, err
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	id := digest([]byte("TailShare managed cache v1" + Fingerprint(e.cfg.Certificate) + digest([]byte(profile))))
	path := filepath.Join(base, "drive-v1-"+id)
	if err = makeCacheDir(path); err != nil {
		return nil, err
	}
	if _, busy := activeProfiles.LoadOrStore(dirLockKey(path), true); busy {
		return nil, ErrBusy
	}
	return &CacheProfile{e: e, root: path, profile: profile, limit: limit, active: map[string]*cacheReservation{}}, nil
}

func makeCacheDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return privateDir(path)
}

func tierName(cas bool, p drivePeer) string {
	prefix := "snap-"
	if cas {
		prefix = "cas-"
	}
	return prefix + digest([]byte(p.id)) + "-" + digest([]byte(p.pin))
}

// List only owned tiers and refuse symlinks, including empty scopes.
func (p *CacheProfile) tiers() ([]string, error) {
	if p.closed {
		return nil, ErrClosed
	}
	if err := privateDir(p.root); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(p.root)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		kind, key, _ := strings.Cut(f.Name(), "-")
		peer, pin, _ := strings.Cut(key, "-")
		if kind != "snap" && kind != "cas" || !isCacheID(peer) || !isCacheID(pin) || !f.IsDir() {
			return nil, ErrFile
		}
		if err := privateDir(filepath.Join(p.root, f.Name())); err != nil {
			return nil, err
		}
		names = append(names, f.Name())
	}
	return names, nil
}

// scanTier is used for idle admission accounting and explicit maintenance.
// A usage query can race eviction or publication. Ignore vanished entries
// only while a reservation still accounts for the complete tier budget.
func (p *CacheProfile) scanTier(ctx context.Context, name string) (size int64, pins int, err error) {
	path := filepath.Join(p.root, name)
	cas := strings.HasPrefix(name, "cas-")
	prefix := "tailshare-"
	if cas {
		prefix = "cas-v1-"
	}
	active := p.active[name] != nil
	err = filepath.WalkDir(path, func(file string, d os.DirEntry, err error) error {
		if active && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if file == path {
			return privateDir(file)
		}
		if d.IsDir() {
			id, ok := strings.CutPrefix(d.Name(), prefix)
			if !ok || !isCacheID(id) || filepath.Dir(file) != path {
				return ErrFile
			}
			err = privateDir(file)
			if active && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() || filepath.Dir(filepath.Dir(file)) != path {
			return ErrFile
		}
		switch {
		case cacheBlockName(d.Name()):
			st, err := d.Info()
			if active && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !st.Mode().IsRegular() || st.Size() < 0 || st.Size() > maxIndex {
				return ErrFile
			}
			size += st.Size()
		case !cas && d.Name() == "index":
			pins++
		case !cas && d.Name() == "label", strings.HasPrefix(d.Name(), ".tmp-"):
		default:
			return ErrFile
		}
		return nil
	})
	return
}

func (p *CacheProfile) usage(ctx context.Context, measureActive bool, skip string) (CacheUsage, error) {
	names, err := p.tiers()
	if err != nil {
		return CacheUsage{}, err
	}
	u := CacheUsage{Limit: p.limit}
	for _, name := range names {
		if name == skip {
			continue
		}
		r := p.active[name]
		if r != nil {
			u.Committed += r.limit
			u.Active += r.users
			if !measureActive {
				continue
			}
		}
		n, pins, err := p.scanTier(ctx, name)
		if err != nil {
			return CacheUsage{}, err
		}
		if strings.HasPrefix(name, "cas-") {
			u.CASBytes += n
		} else {
			u.SnapshotBytes += n
			u.Pins += pins
		}
		if r == nil {
			u.Committed += n
		}
	}
	return u, ctx.Err()
}

// Usage samples retained bytes across all peers, including retired keys.
func (p *CacheProfile) Usage(ctx context.Context) (CacheUsage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usage(ctx, true, "")
}

// SetLimit changes this handle's quota without evicting data or invalidating
// readers. ErrBusy means active reservations or retained data would not fit.
func (p *CacheProfile) SetLimit(ctx context.Context, limit int64) error {
	if limit <= 0 || limit > 1<<40 {
		return ErrFile
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	u, err := p.usage(ctx, false, "")
	if err != nil {
		return err
	}
	if u.Committed > limit {
		return ErrBusy
	}
	p.limit = limit
	return nil
}

// The profile mutex serializes reservations and cleanup. No host code or
// network operation runs under it. A snapshot pool shares one reservation.
func (p *CacheProfile) reserve(ctx context.Context, peer drivePeer, cas bool, limit int64) (string, func(), error) {
	if p.e.ctx.Err() != nil {
		return "", nil, ErrClosed
	}
	if peer.id == "" || !validDigest(peer.pin) || p.e.targetPin(ctx, peer.id) != peer.pin {
		return "", nil, ErrUntrusted
	}
	if limit <= 0 || limit > 1<<40 {
		return "", nil, ErrFile
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	name := tierName(cas, peer)
	dir := filepath.Join(p.root, name)
	r := p.active[name]
	if r == nil {
		u, err := p.usage(ctx, false, name)
		if err != nil {
			return "", nil, err
		}
		if u.Committed > p.limit-limit {
			return "", nil, ErrBusy
		}
		if err = makeCacheDir(dir); err != nil {
			return "", nil, err
		}
		current, _, err := p.scanTier(ctx, name)
		if err != nil {
			return "", nil, err
		}
		if current > limit {
			return "", nil, ErrBusy
		}
		r = &cacheReservation{limit: limit}
		p.active[name] = r
	} else if cas || r.limit != limit {
		return "", nil, ErrBusy
	}
	r.users++
	return dir, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		r.users--
		if r.users == 0 {
			delete(p.active, name)
		}
	}, nil
}

// OpenCAS reserves capacity until the ContentStore is closed.
func (p *CacheProfile) OpenCAS(ctx context.Context, peer string, limit int64) (*ContentStore, error) {
	target := drivePeer{peer, p.e.targetPin(ctx, peer)}
	dir, release, err := p.reserve(ctx, target, true, limit)
	if err != nil {
		return nil, err
	}
	s, err := p.e.openCAS(dir, p.profile, target, limit)
	if err != nil {
		release()
		return nil, err
	}
	s.releaseProfile = release
	if err = s.status(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// SmartReader opens the snapshot tier for a single verified peer. Leave
// cfg.Dir empty. DiskBytes reserves a shared pool for that peer and pin.
func (p *CacheProfile) SmartReader(ctx context.Context, r *RemoteDrive, cfg CacheConfig) (*SmartReader, error) {
	if r == nil || r.e != p.e || len(r.peers) != 1 || !r.canRead() {
		return nil, ErrRejected
	}
	return p.reader(ctx, r, cfg, false)
}

// OpenPinned reads a previously pinned snapshot without making any network
// requests. The current pin and Drive ACL still apply to every cached read.
func (p *CacheProfile) OpenPinned(ctx context.Context, peer, id string, cfg CacheConfig) (*SmartReader, error) {
	if !isCacheID(id) || peer == "" {
		return nil, ErrFile
	}
	r := &RemoteDrive{e: p.e, id: id, peers: []drivePeer{{peer, p.e.targetPin(ctx, peer)}}}
	if !validDigest(r.peers[0].pin) {
		return nil, ErrUntrusted
	}
	if !r.canRead() {
		return nil, ErrRejected
	}
	return p.reader(ctx, r, cfg, true)
}
func (p *CacheProfile) reader(ctx context.Context, r *RemoteDrive, cfg CacheConfig, offline bool) (*SmartReader, error) {
	if cfg.Dir != "" {
		return nil, ErrFile
	}
	dir, release, err := p.reserve(ctx, r.peers[0], false, cfg.DiskBytes)
	if err != nil {
		return nil, err
	}
	cfg.Dir = dir
	if offline {
		r.snapshot, err = readPinnedIndex(filepath.Join(dir, "tailshare-"+r.id), r.id)
		if err != nil || r.total > min(p.e.cfg.MaxFileSize, p.e.cfg.MaxInboxBytes) {
			release()
			return nil, ErrFile
		}
	}
	c, err := r.smartReader(ctx, cfg, offline)
	if err != nil {
		release()
		return nil, err
	}
	c.releaseProfile = release
	if !r.canRead() {
		c.Close()
		return nil, ErrRejected
	}
	return c, nil
}

// PinnedEntries lists only snapshots currently authorized for this peer.
func (p *CacheProfile) PinnedEntries(ctx context.Context, peer string) ([]DriveEntry, error) {
	target := drivePeer{peer, p.e.targetPin(ctx, peer)}
	if peer == "" || !validDigest(target.pin) {
		return nil, ErrUntrusted
	}
	if p.e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	rows, err := p.pinned(ctx, tierName(false, target))
	if err != nil {
		return nil, err
	}
	visible := rows[:0]
	for _, r := range rows {
		if p.e.driveAllowed(peer, target.pin, "drive", r.ID, false) {
			visible = append(visible, r)
		}
	}
	if p.e.cfg.Pin(peer) != target.pin {
		return nil, ErrUntrusted
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	return visible[:len(visible):len(visible)], nil
}
func (p *CacheProfile) pinned(ctx context.Context, name string) ([]DriveEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	tiers, err := p.tiers()
	if err != nil {
		return nil, err
	}
	for _, t := range tiers {
		if t == name {
			return PinnedEntries(ctx, filepath.Join(p.root, t))
		}
	}
	return nil, nil
}

// Clear removes all managed data including offline pins. Any affected
// live handle makes the whole operation fail with ErrBusy before deletion.
func (p *CacheProfile) Clear(ctx context.Context) error { return p.clear(ctx, "", "") }

// ClearPeer discards every retained generation for peer, including prior pins.
func (p *CacheProfile) ClearPeer(ctx context.Context, peer string) error {
	if peer == "" {
		return ErrFile
	}
	return p.clear(ctx, digest([]byte(peer)), "")
}

// PurgeRevoked discards old generations for peer. If the peer is no
// longer paired, all its generations are discarded. Serialize pairing
// changes with this operation in the host.
func (p *CacheProfile) PurgeRevoked(ctx context.Context, peer string) error {
	if peer == "" {
		return ErrFile
	}
	pin := p.e.cfg.Pin(peer)
	if pin != "" && !validDigest(pin) {
		return ErrUntrusted
	}
	return p.clear(ctx, digest([]byte(peer)), digest([]byte(pin)))
}

func (p *CacheProfile) clear(ctx context.Context, peer, keep string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	names, err := p.tiers()
	if err != nil {
		return err
	}
	var remove []string
	for _, name := range names {
		_, tail, _ := strings.Cut(name, "-")
		id, pin, _ := strings.Cut(tail, "-")
		if peer != "" && (id != peer || pin == keep) {
			continue
		}
		if p.active[name] != nil {
			return ErrBusy
		}
		if _, _, err := p.scanTier(ctx, name); err != nil {
			return err
		}
		remove = append(remove, name)
	}
	for _, name := range remove {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(p.root, name)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Close releases this profile after all readers and stores are closed.
// Closing never erases data.
func (p *CacheProfile) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.active) > 0 {
		return ErrBusy
	}
	if !p.closed {
		p.closed = true
		activeProfiles.Delete(dirLockKey(p.root))
	}
	return nil
}
