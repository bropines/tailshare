package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The global registry protects only references. A reference covers either a
// reader lease or an operation waiting for this root. Never enter a pool or
// do filesystem work while holding cacheLock. A reader takes diskMu before
// pool.mu, never the other way round.
var cacheLock sync.Mutex
var cachePools = map[string]*cachePool{}

type cachePool struct {
	refs   int        // cacheLock
	mu     sync.Mutex // root leases and disk byte accounting
	active map[string]*SmartReader
	idle   []idleCache
	limit  int64
}

func retainPool(root string) *cachePool {
	cacheLock.Lock()
	defer cacheLock.Unlock()
	p := cachePools[root]
	if p == nil {
		p = &cachePool{active: make(map[string]*SmartReader)}
		cachePools[root] = p
	}
	p.refs++
	return p
}
func (p *cachePool) drop(root string) {
	cacheLock.Lock()
	defer cacheLock.Unlock()
	p.refs--
	if p.refs == 0 {
		delete(cachePools, root)
	}
}

type idleCache struct {
	path     string
	size     int64
	modified time.Time
	pinned   bool
}

func readPinnedIndex(dir, id string) (snapshot, error) {
	if err := privateDir(dir); err != nil {
		return snapshot{}, err
	}
	b, err := readCacheFile(filepath.Join(dir, "index"), maxIndex)
	if err != nil {
		return snapshot{}, err
	}
	if digest(b) != id {
		return snapshot{}, ErrFile
	}
	return parseIndex(b, 1<<40)
}

func isCacheID(id string) bool { return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == "" }
func cacheDirs(dir string) ([]string, error) {
	if dir == "" {
		return nil, ErrFile
	}
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, f := range files {
		id, ok := strings.CutPrefix(f.Name(), "tailshare-")
		if ok && f.IsDir() && isCacheID(id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// ListPinned lists local snapshot IDs with valid manifests. An application
// must establish trust in the ID separately before opening it.
func ListPinned(dir string) ([]string, error) {
	rows, err := PinnedEntries(context.Background(), dir)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids, nil
}

// PinnedEntries reads only validated indexes and never opens a block pool.
func PinnedEntries(ctx context.Context, dir string) ([]DriveEntry, error) {
	ids, err := cacheDirs(dir)
	if err != nil {
		return nil, err
	}
	rows := []DriveEntry{}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s, err := readPinnedIndex(filepath.Join(dir, "tailshare-"+id), id); err == nil {
			if len(rows) >= 4096 {
				return nil, ErrFile
			}
			name := id
			if b, err := readCacheFile(filepath.Join(dir, "tailshare-"+id, "label"), 240); err == nil && safeName(string(b)) {
				name = string(b)
			}
			rows = append(rows, DriveEntry{ID: id, Name: name, Size: s.total})
		}
	}
	return rows, nil
}

func cacheBlockName(name string) bool {
	id, ok := strings.CutSuffix(name, ".blk")
	return ok && isCacheID(id)
}
func removeSnapshot(path string) error {
	if err := privateDir(path); err != nil {
		return err
	}
	files, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	if err := removeCacheFile(filepath.Join(path, "index")); err != nil {
		return err
	}
	for _, f := range files {
		if f.Type().IsRegular() && (f.Name() == "label" || cacheBlockName(f.Name()) || strings.HasPrefix(f.Name(), ".tmp-")) {
			if err := removeCacheFile(filepath.Join(path, f.Name())); err != nil {
				return err
			}
		}
	}
	return os.Remove(path)
}

// ClearDriveCache removes all cached snapshots, including pins. It fails
// before deleting anything if a reader still owns a lease in this process.
func ClearDriveCache(dir string) error {
	if dir == "" {
		return ErrFile
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	p := retainPool(root)
	defer p.drop(root)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.active) != 0 {
		return ErrBusy
	}
	ids, err := cacheDirs(root)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := removeSnapshot(filepath.Join(root, "tailshare-"+id)); err != nil {
			return err
		}
	}
	return nil
}

func (p *cachePool) scan(root string) error {
	ids, err := cacheDirs(root)
	if err != nil {
		return err
	}
	for _, id := range ids {
		path := filepath.Join(root, "tailshare-"+id)
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if err := privateDir(path); err != nil {
			return err
		}
		files, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		entry := idleCache{path: path, modified: st.ModTime()}
		for _, f := range files {
			if f.Name() == "index" {
				entry.pinned = true
			}
			if cacheBlockName(f.Name()) {
				info, err := f.Info()
				if err != nil {
					return err
				}
				entry.size += info.Size()
			}
		}
		p.idle = append(p.idle, entry)
	}
	sort.Slice(p.idle, func(i, j int) bool { return p.idle[i].modified.Before(p.idle[j].modified) })
	return nil
}
func (c *SmartReader) acquireDisk() error {
	root := filepath.Dir(c.dir)
	p := retainPool(root)
	defer func() {
		if c.pool == nil {
			p.drop(root)
		}
	}()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.active) == 0 {
		p.limit = c.disk.limit
		p.idle = nil
		if err := p.scan(root); err != nil {
			return err
		}
	}
	if p.active[c.dir] != nil || c.disk.limit != p.limit {
		return ErrBusy
	}
	if c.drive.e == nil {
		if _, err := readPinnedIndex(c.dir, c.drive.id); err != nil {
			return err
		}
	}
	if err := c.initDisk(); err != nil {
		return err
	}
	for i, item := range p.idle {
		if item.path == c.dir {
			p.idle = append(p.idle[:i], p.idle[i+1:]...)
			break
		}
	}
	c.pool = p
	p.active[c.dir] = c
	if err := c.makeRoom(0); err != nil {
		c.releaseLocked()
		return err
	}
	return nil
}
func (c *SmartReader) releaseDisk() {
	if p := c.pool; p != nil {
		p.mu.Lock()
		c.releaseLocked()
		p.mu.Unlock()
		p.drop(filepath.Dir(c.dir))
	}
}
func (c *SmartReader) releaseLocked() {
	p := c.pool
	delete(p.active, c.dir)
	c.pool = nil
	if len(p.active) == 0 {
		return
	}
	_, err := os.Lstat(filepath.Join(c.dir, "index"))
	p.idle = append(p.idle, idleCache{c.dir, c.disk.used, time.Now(), !errors.Is(err, os.ErrNotExist)})
}

// Prefer reclaiming closed unpinned snapshots, then local cold blocks.
// Never remove another active reader's files or evict an offline pin.
func (c *SmartReader) makeRoom(n int64) error {
	p := c.pool
	available := p.limit
	for _, r := range p.active {
		if r != c && r.reservingPin {
			available -= r.unique
		} else {
			available -= r.disk.used
		}
	}
	for _, s := range p.idle {
		available -= s.size
	}
	if available >= n {
		return nil
	}
	for i := 0; i < len(p.idle) && available < n; {
		s := p.idle[i]
		if s.pinned {
			i++
			continue
		}
		if err := removeSnapshot(s.path); err != nil {
			return err
		}
		available += s.size
		p.idle = append(p.idle[:i], p.idle[i+1:]...)
	}
	if available >= n {
		return nil
	}
	if c.reservingPin || available+c.disk.used < n {
		return ErrBusy
	}
	if _, err := os.Lstat(filepath.Join(c.dir, "index")); !errors.Is(err, os.ErrNotExist) {
		return ErrBusy
	}
	return c.disk.reserve(c.disk.limit-c.disk.used+n-available, c.dir)
}
