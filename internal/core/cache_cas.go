package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ContentStore is an optional local content-addressed cache for one profile,
// peer and pair of certificates. Share the pointer, never copy the value.
type ContentStore struct {
	releaseProfile func()
	e              *Engine
	peer           drivePeer
	dir            string
	mu             sync.Mutex
	closed         bool
	users          int
	disk           cacheLRU
	stats          CASStats
}

// CASStats reports disk payloads including manifests. Read counters include
// exports, but exclude maintenance scans and internal deduplication checks.
type CASStats struct {
	Bytes, Limit, Blocks                         int64
	Hits, Misses, HitBytes, Corrupt, WriteErrors int64
}

var activeStores sync.Map

// OpenCAS creates or reopens a private store under an absolute directory.
// Supply a stable, non-secret profile ID and the already paired peer ID.
// Each scope has an independent byte ceiling and at most one open handle.
func (e *Engine) OpenCAS(dir, profile, peer string, maxBytes int64) (*ContentStore, error) {
	if e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	if !filepath.IsAbs(dir) || profile == "" || peer == "" || maxBytes <= 0 || maxBytes > 1<<40 {
		return nil, ErrFile
	}
	pin := e.cfg.Pin(peer)
	if !validDigest(pin) {
		return nil, ErrUntrusted
	}
	return e.openCAS(dir, profile, drivePeer{peer, pin}, maxBytes)
}
func (e *Engine) openCAS(dir, profile string, target drivePeer, maxBytes int64) (*ContentStore, error) {
	peer, pin := target.id, target.pin
	scope := digest([]byte("TailShare CAS v1" + Fingerprint(e.cfg.Certificate) + digest([]byte(profile)) + digest([]byte(peer)) + pin))
	dir = filepath.Join(dir, "cas-v1-"+scope)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	key := dirLockKey(dir)
	if _, busy := activeStores.LoadOrStore(key, true); busy {
		return nil, ErrBusy
	}
	s := &ContentStore{dir: dir, e: e, peer: drivePeer{peer, pin}, disk: newLRU(maxBytes)}
	if err = s.init(); err != nil {
		activeStores.Delete(key)
		return nil, err
	}
	return s, nil
}

func (s *ContentStore) init() error {
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		files, err := d.ReadDir(256)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		for _, f := range files {
			name := f.Name()
			path := filepath.Join(s.dir, name)
			if strings.HasPrefix(name, ".tmp-") && f.Type().IsRegular() {
				if err := removeCacheFile(path); err != nil {
					return err
				}
				continue
			}
			id, ok := strings.CutSuffix(name, ".blk")
			if !ok || !isCacheID(id) {
				return ErrFile
			}
			st, err := f.Info()
			if err != nil || !st.Mode().IsRegular() {
				return ErrFile
			}
			if st.Size() <= 0 || st.Size() > maxIndex {
				if err := removeCacheFile(path); err != nil {
					return err
				}
				continue
			}
			var k cacheKey
			_, _ = hex.Decode(k.hash[:], []byte(id))
			k.size = int(st.Size())
			s.disk.add(k, nil)
			if len(s.disk.entries) > maxExtents+1 {
				return ErrBusy
			}
		}
	}
	return s.disk.reserve(0, s.dir)
}

func (s *ContentStore) status(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.e.ctx.Err() != nil {
		return ErrClosed
	}
	if s.e.cfg.Pin(s.peer.id) != s.peer.pin {
		return ErrUntrusted
	}
	return nil
}
func (s *ContentStore) retain(ctx context.Context) error {
	if err := s.status(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.users++
	return nil
}
func (s *ContentStore) release() { s.mu.Lock(); s.users--; s.mu.Unlock() }

// Close releases this store's directory lease. Close all attached readers
// first. It does not erase the cached bytes.
func (s *ContentStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users != 0 {
		return ErrBusy
	}
	if !s.closed {
		s.closed = true
		activeStores.Delete(dirLockKey(s.dir))
		if s.releaseProfile != nil {
			s.releaseProfile()
		}
	}
	return nil
}

// Clear removes cached blocks and manifests. It works even after revocation.
func (s *ContentStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.users != 0 {
		return ErrBusy
	}
	return s.disk.reserve(s.disk.limit, s.dir)
}

func (s *ContentStore) Stats() CASStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Bytes = s.disk.used
	st.Limit = s.disk.limit
	st.Blocks = int64(len(s.disk.entries))
	return st
}

// readLocked always authenticates an object against the caller's key, even
// after a successful Verify. The directory is private to this process.
func (s *ContentStore) readLocked(k cacheKey) ([]byte, error) {
	if s.disk.entries[k] == nil {
		return nil, ErrFile
	}
	path := filepath.Join(s.dir, k.name())
	b, err := readCacheFile(path, int64(k.size))
	if err == nil && len(b) == k.size && sha256.Sum256(b) == k.hash {
		return b, nil
	}
	if err != nil && !os.IsNotExist(err) && err != ErrFile {
		return nil, err
	}
	if err = removeCacheFile(path); err != nil {
		return nil, err
	}
	s.disk.remove(k)
	s.stats.Corrupt++
	return nil, ErrFile
}

func (s *ContentStore) get(ctx context.Context, k cacheKey) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b, err := s.readLocked(k)
	if err != nil {
		s.stats.Misses++
		return nil, err
	}
	s.disk.touch(k)
	s.stats.Hits++
	s.stats.HitBytes += int64(len(b))
	return b, nil
}

// put only receives immutable bytes already checked or hashed by the SDK.
func (s *ContentStore) put(ctx context.Context, k cacheKey, b []byte) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.stats.WriteErrors++
		}
	}()
	if s.disk.touch(k) != nil {
		if _, err = s.readLocked(k); err != ErrFile {
			return err
		}
	}
	if int64(k.size) > s.disk.limit {
		return ErrBusy
	}
	// A corrupt file may already have the correct name but a different
	// size when the cache is reopened. Retire that old key before repair.
	if _, statErr := os.Lstat(filepath.Join(s.dir, k.name())); statErr == nil {
		for other := range s.disk.entries {
			if other.hash == k.hash {
				if _, err = s.readLocked(other); err != ErrFile {
					return ErrFile
				}
				break
			}
		}
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	if len(s.disk.entries) >= maxExtents+1 {
		victim := s.disk.order.Back().Value.(*cacheEntry).key
		if err = removeCacheFile(filepath.Join(s.dir, victim.name())); err != nil {
			return err
		}
		s.disk.remove(victim)
	}
	if err = s.disk.reserve(int64(k.size), s.dir); err != nil {
		return err
	}
	if err = writeCacheFile(filepath.Join(s.dir, k.name()), b); err != nil {
		return err
	}
	s.disk.add(k, nil)
	return nil
}
func (s *ContentStore) putManifest(ctx context.Context, snap snapshot) error {
	b := snap.encode()
	return s.put(ctx, cacheKey{sha256.Sum256(b), len(b)}, b)
}

// Verify checks all objects currently present, discards corrupt objects
// and returns the number removed. The store must be idle.
func (s *ContentStore) Verify(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrClosed
	}
	if s.users != 0 {
		return 0, ErrBusy
	}
	removed := 0
	for k := range s.disk.entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if _, err := s.readLocked(k); err == ErrFile {
			removed++
		} else if err != nil {
			return removed, err
		}
	}
	return removed, ctx.Err()
}

// Prime indexes an explicitly selected basis file once, without changing its
// seek position. The result is a Drive snapshot ID. This is a cache, so some
// objects may already be evicted if the snapshot exceeds the available space.
func (s *ContentStore) Prime(ctx context.Context, basis *os.File) (string, error) {
	if basis == nil {
		return "", ErrFile
	}
	if err := s.retain(ctx); err != nil {
		return "", err
	}
	defer s.release()
	if r := s.e.cfg.Resources; r != nil {
		if err := r.driveFlight.acquire(ctx, s.e.ctx, maxExtent, r.cacheLimit); err != nil {
			return "", err
		}
		defer r.driveFlight.release(maxExtent)
		if err := r.hash(ctx, s.e.ctx); err != nil {
			return "", err
		}
		defer r.releaseHash()
	}
	snap, err := scanSnapshotWith(ctx, basis, func(k cacheKey, b []byte) error {
		if err := s.status(ctx); err != nil {
			return err
		}
		return s.put(ctx, k, b)
	})
	if err != nil {
		return "", err
	}
	if err = s.status(ctx); err != nil {
		return "", err
	}
	data := snap.encode()
	k := cacheKey{sha256.Sum256(data), len(data)}
	if err = s.put(ctx, k, data); err != nil {
		return "", err
	}
	return hex.EncodeToString(k.hash[:]), nil
}

// Export reconstructs a trusted local snapshot as a private temporary file,
// verifies its full SHA-256 and rewinds it. The caller owns Close and Remove.
// A missing block fails the export without making any network request.
func (s *ContentStore) Export(ctx context.Context, id, privateDirPath string) (*os.File, error) {
	if !isCacheID(id) || !filepath.IsAbs(privateDirPath) {
		return nil, ErrFile
	}
	if err := s.retain(ctx); err != nil {
		return nil, err
	}
	defer s.release()
	check := func() error {
		if err := s.status(ctx); err != nil {
			return err
		}
		if !s.e.driveAllowed(s.peer.id, s.peer.pin, "drive", id, false) {
			return ErrRejected
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	if err := privateDir(privateDirPath); err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(privateDirPath)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(dirLockKey(s.dir), dirLockKey(dir)); err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return nil, ErrFile
	}
	if r := s.e.cfg.Resources; r != nil {
		if err := r.driveFlight.acquire(ctx, s.e.ctx, maxExtent, r.cacheLimit); err != nil {
			return nil, err
		}
		defer r.driveFlight.release(maxExtent)
		if err := r.hash(ctx, s.e.ctx); err != nil {
			return nil, err
		}
		defer r.releaseHash()
	}
	var k cacheKey
	_, _ = hex.Decode(k.hash[:], []byte(id))
	s.mu.Lock()
	st, err := os.Lstat(filepath.Join(s.dir, k.name()))
	s.mu.Unlock()
	if err != nil || st.Size() < 32 || st.Size() > maxIndex {
		return nil, ErrFile
	}
	k.size = int(st.Size())
	b, err := s.get(ctx, k)
	if err != nil {
		return nil, err
	}
	snap, err := parseIndex(b, min(s.e.cfg.MaxFileSize, s.e.cfg.MaxInboxBytes))
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".tailshare-export-")
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	for _, p := range snap.parts {
		if err := check(); err != nil {
			return nil, err
		}
		data, err := s.get(ctx, keyOf(p))
		if err != nil {
			return nil, err
		}
		h.Write(data)
		if _, err = f.Write(data); err != nil {
			return nil, err
		}
	}
	if !bytes.Equal(h.Sum(nil), snap.sum[:]) {
		return nil, ErrFile
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := check(); err != nil {
		return nil, err
	}
	keep = true
	return f, nil
}

// SmartReaderWithCAS shares validated extents across revisions for one peer.
// Use RAMBytes and Prefetch as usual. The CAS replaces the per-snapshot disk
// tier. A single peer is required to keep trust domains independent.
func (r *RemoteDrive) SmartReaderWithCAS(ctx context.Context, cfg CacheConfig, s *ContentStore) (*SmartReader, error) {
	if s == nil || r.e == nil || s.e != r.e || len(r.peers) != 1 || r.peers[0] != s.peer {
		return nil, ErrUntrusted
	}
	if cfg.DiskBytes != 0 || cfg.Dir != "" {
		return nil, ErrFile
	}
	if !r.canRead() {
		return nil, ErrRejected
	}
	if err := s.retain(ctx); err != nil {
		return nil, err
	}
	c, err := r.SmartReader(ctx, cfg)
	if err != nil {
		s.release()
		return nil, err
	}
	c.cas = s
	return c, nil
}
