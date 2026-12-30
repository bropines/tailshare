package core

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type cacheKey struct {
	hash [32]byte
	size int
}

func keyOf(p extent) cacheKey   { return cacheKey{p.hash, p.size} }
func (k cacheKey) name() string { return hex.EncodeToString(k.hash[:]) + ".blk" }

type cacheEntry struct {
	shared *list.Element // optional RAM-only global eviction link
	key    cacheKey
	data   []byte // nil in the disk LRU
	held   bool   // present at the start of an export and still needed
}
type cacheLRU struct {
	limit, used int64
	order       list.List
	entries     map[cacheKey]*list.Element
}

func newLRU(limit int64) cacheLRU {
	return cacheLRU{limit: limit, entries: make(map[cacheKey]*list.Element)}
}
func (l *cacheLRU) touch(k cacheKey) *cacheEntry {
	if e := l.entries[k]; e != nil {
		item := e.Value.(*cacheEntry)
		if item.held {
			item.held = false
			l.entries[k] = l.order.PushFront(item)
		} else {
			l.order.MoveToFront(e)
		}
		return item
	}
	return nil
}
func (l *cacheLRU) add(k cacheKey, b []byte) {
	if l.touch(k) == nil {
		l.entries[k] = l.order.PushFront(&cacheEntry{key: k, data: b})
		l.used += int64(k.size)
	}
}
func (l *cacheLRU) remove(k cacheKey) {
	if e := l.entries[k]; e != nil {
		l.order.Remove(e)
		delete(l.entries, k)
		l.used -= int64(k.size)
	}
}

// During a full export, a miss at the beginning of a large file must not
// evict a saved extent near the end. Take the initial entries out of the
// eviction queue. touch requeues each after its first read, even if corrupt.
// The bytes remain included in the quota until actually removed.
func (l *cacheLRU) hold() {
	for _, e := range l.entries {
		l.order.Remove(e)
		e.Value.(*cacheEntry).held = true
	}
}

func (l *cacheLRU) release() {
	for k, e := range l.entries {
		if e.Value.(*cacheEntry).held {
			l.touch(k)
		}
	}
}

func (l *cacheLRU) reserve(n int64, dir string) error {
	for l.used > l.limit-n {
		if l.order.Len() == 0 {
			return ErrBusy
		}
		k := l.order.Back().Value.(*cacheEntry).key
		if dir != "" {
			if err := removeCacheFile(filepath.Join(dir, k.name())); err != nil {
				return err
			}
		}
		l.remove(k)
	}
	return nil
}

func cachePath(cfg CacheConfig, id string) (string, error) {
	if cfg.Dir == "" || cfg.DiskBytes <= 0 || !isCacheID(id) {
		return "", ErrFile
	}
	return filepath.Abs(filepath.Join(cfg.Dir, "tailshare-"+id))
}
func privateDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return os.ErrPermission
	}
	return nil
}
func removeCacheFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func readCacheFile(path string, limit int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, ErrFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, st.Size())
	_, err = io.ReadFull(f, b)
	return b, err
}
func writeCacheFile(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// The subdirectory belongs to exactly one immutable snapshot. Rebuild the
// byte accounting on open, but defer the expensive SHA check until a hit.
func (c *SmartReader) initDisk() error {
	if err := os.MkdirAll(c.dir, 0700); err != nil {
		return err
	}
	if err := privateDir(c.dir); err != nil {
		return err
	}
	valid := make(map[string]cacheKey)
	for _, p := range c.drive.parts {
		k := keyOf(p)
		if old, ok := valid[k.name()]; ok {
			if old != k {
				return ErrFile
			}
			continue
		}
		valid[k.name()] = k
		c.unique += int64(k.size)
	}
	files, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		path := filepath.Join(c.dir, f.Name())
		if f.Name() == "index" {
			if c.unique > c.disk.limit {
				return ErrFile
			} // never evict a pinned snapshot
			continue
		}
		if strings.HasPrefix(f.Name(), ".tmp-") && f.Type().IsRegular() {
			if err := removeCacheFile(path); err != nil {
				return err
			}
			continue
		}
		k, ok := valid[f.Name()]
		if !ok {
			continue
		}
		st, err := f.Info()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return ErrFile
		}
		if st.Size() != int64(k.size) {
			if err := removeCacheFile(path); err != nil {
				return err
			}
			continue
		}
		c.disk.add(k, nil)
	}
	return c.disk.reserve(0, c.dir)
}

func (c *SmartReader) loadDisk(ctx context.Context, k cacheKey) []byte {
	if c.dir == "" {
		return nil
	}
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if ctx.Err() != nil || c.disk.touch(k) == nil {
		return nil
	}
	path := filepath.Join(c.dir, k.name())
	b, err := readCacheFile(path, int64(k.size))
	if err == nil && len(b) == k.size && sha256.Sum256(b) == k.hash {
		return b
	}
	if removeCacheFile(path) == nil {
		c.pool.mu.Lock()
		c.disk.remove(k)
		c.pool.mu.Unlock()
	}
	return nil
}
func (c *SmartReader) storeDisk(ctx context.Context, k cacheKey, b []byte) error {
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if int64(k.size) > c.disk.limit {
		return ErrFile
	}
	if c.disk.touch(k) != nil {
		return ErrFile
	}
	// Charge the extent while writing, then commit or refund under the
	// root lock. Only this snapshot's disk queue waits on the actual write.
	n := int64(k.size)
	c.pool.mu.Lock()
	if err := c.makeRoom(n); err != nil {
		c.pool.mu.Unlock()
		return err
	}
	c.disk.used += n
	c.pool.mu.Unlock()
	err := writeCacheFile(filepath.Join(c.dir, k.name()), b)
	c.pool.mu.Lock()
	c.disk.used -= n
	if err == nil {
		c.disk.add(k, nil)
	}
	c.pool.mu.Unlock()
	return err
}
