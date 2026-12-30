package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// CacheConfig limits retained payloads. Zero disables a tier. A positive
// RAMBytes also bounds the reader's separate in-flight byte window. One
// oversize extent may load alone. Dir must be application-private and
// managed by one process.
type CacheConfig struct {
	RAMBytes, DiskBytes int64
	Dir                 string
	Prefetch            bool
}

type cacheFlight struct {
	done          chan struct{}
	cancel        context.CancelFunc
	waiters       int
	remote        bool
	data          []byte
	err, storeErr error
}

// SmartReader shares immutable blocks across concurrent requests. Close
// releases the directory lease and cancels outstanding requests.
type SmartReader struct {
	offline                      bool
	releaseProfile               func()
	drive                        *RemoteDrive
	cas                          *ContentStore
	ctx                          context.Context
	cancel                       context.CancelFunc
	mu                           sync.Mutex
	diskMu                       sync.Mutex
	reservingPin                 bool // pool.mu
	flights                      cacheGate
	active                       int
	clearing                     bool
	wg                           sync.WaitGroup
	once                         sync.Once
	ram                          *ramTier
	disk                         cacheLRU
	resources                    *ResourceBudget
	dir                          string
	pool                         *cachePool
	unique                       int64
	pending                      map[cacheKey]*cacheFlight
	prefetch, pinning, exporting bool
	speculative                  *cacheFlight
	last                         int
}

func (r *RemoteDrive) SmartReader(ctx context.Context, cfg CacheConfig) (*SmartReader, error) {
	return r.smartReader(ctx, cfg, r.e == nil)
}
func (r *RemoteDrive) smartReader(ctx context.Context, cfg CacheConfig, offline bool) (*SmartReader, error) {
	if cfg.RAMBytes < 0 || cfg.DiskBytes < 0 {
		return nil, ErrFile
	}
	var resources *ResourceBudget
	if r.e != nil {
		resources = r.e.cfg.Resources
	}
	c := &SmartReader{drive: r, offline: offline, resources: resources, ram: newRAM(cfg.RAMBytes, resources), disk: newLRU(cfg.DiskBytes), pending: make(map[cacheKey]*cacheFlight), prefetch: cfg.Prefetch, last: -1}
	c.ctx, c.cancel = context.WithCancel(ctx)
	if err := c.status(ctx); err != nil {
		c.cancel()
		return nil, err
	}
	if cfg.DiskBytes > 0 {
		dir, err := cachePath(cfg, r.id)
		if err == nil {
			c.dir = dir
			err = c.acquireDisk()
		}
		if err != nil {
			c.cancel()
			return nil, err
		}
	}
	return c, nil
}

// OpenPinnedDrive verifies a locally pinned index against a trusted ID.
// Missing or invalid blocks fail closed without contacting any peers.
func OpenPinnedDrive(ctx context.Context, id string, cfg CacheConfig) (*SmartReader, error) {
	dir, err := cachePath(cfg, id)
	if err != nil {
		return nil, err
	}
	s, err := readPinnedIndex(dir, id)
	if err != nil {
		return nil, err
	}
	r := &RemoteDrive{snapshot: s, id: id}
	return r.SmartReader(ctx, cfg)
}

func (c *SmartReader) Size() int64    { return c.drive.Size() }
func (c *SmartReader) SHA256() string { return c.drive.SHA256() }
func (c *SmartReader) status(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.ctx.Err() != nil || c.drive.e != nil && c.drive.e.ctx.Err() != nil {
		return ErrClosed
	}
	return nil
}

func (c *SmartReader) start(i int) *cacheFlight {
	k := keyOf(c.drive.parts[i])
	ctx, cancel := context.WithCancel(c.ctx)
	f := &cacheFlight{done: make(chan struct{}), cancel: cancel}
	c.pending[k] = f
	c.active++
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer cancel()
		// Hold both reservations until the completed flight has been
		// published to its waiters and retained in RAM where possible.
		engine := c.ctx
		if c.drive.e != nil {
			engine = c.drive.e.ctx
		}
		n := int64(k.size)
		if f.err = c.flights.acquire(ctx, engine, n, c.flightLimit); f.err == nil {
			defer c.flights.release(n)
			if r := c.resources; r != nil {
				if f.err = r.driveFlight.acquire(ctx, engine, n, r.cacheLimit); f.err == nil {
					defer r.driveFlight.release(n)
				}
			}
			if f.err == nil {
				c.fill(ctx, i, k, f)
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.active--
		if c.speculative == f {
			c.speculative = nil
		}
		if c.pending[k] != f {
			f.err = context.Canceled
		} else {
			delete(c.pending, k)
			if f.err == nil && ctx.Err() == nil {
				c.ram.retain(k, f.data)
			}
		}
		close(f.done)
	}()
	return f
}

// Reserve before reading disk or network. A coalesced request reserves once.
// Never wait for disk, hash, quota or a remote peer with reader.mu held.
func (c *SmartReader) fill(ctx context.Context, i int, k cacheKey, f *cacheFlight) {
	if f.err = c.status(ctx); f.err != nil {
		return
	}
	f.data = c.loadDisk(ctx, k)
	if f.data != nil {
		return
	}
	c.mu.Lock()
	hit := c.ram.lookup(k)
	c.mu.Unlock()
	if hit != nil {
		f.data = hit.data
	} else if c.cas != nil {
		f.data, _ = c.cas.get(ctx, k)
		if f.data == nil {
			f.remote = true
			f.data, f.err = c.drive.block(ctx, i)
			if f.err == nil && ctx.Err() == nil && c.drive.canRead() {
				_ = c.cas.put(ctx, k, f.data)
			}
		}
	} else if c.offline {
		f.err = ErrFile
	} else {
		f.remote = true
		f.data, f.err = c.drive.block(ctx, i)
	}
	if f.err == nil && ctx.Err() == nil && c.dir != "" {
		f.storeErr = c.storeDisk(ctx, k, f.data)
	}
}

func (c *SmartReader) block(ctx context.Context, i int, pin bool) ([]byte, error) {
	return c.readBlock(ctx, i, pin, nil)
}

func (c *SmartReader) readBlock(ctx context.Context, i int, pin bool, reused *bool) ([]byte, error) {
	if !c.drive.canRead() {
		return nil, ErrRejected
	}
	k := keyOf(c.drive.parts[i])
	c.mu.Lock()
	if err := c.status(ctx); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if c.clearing {
		c.mu.Unlock()
		return nil, ErrBusy
	}
	if !pin {
		if hit := c.ram.lookup(k); hit != nil {
			if reused == nil {
				c.ahead(i)
			}
			c.mu.Unlock()
			if reused != nil {
				*reused = true
				c.diskMu.Lock()
				c.disk.touch(k)
				c.diskMu.Unlock()
			}
			return hit.data, nil
		}
	}
	f := c.pending[k]
	if f == nil {
		f = c.start(i)
	}
	f.waiters++
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		c.mu.Lock()
		f.waiters--
		if f.waiters == 0 && c.pending[k] == f {
			delete(c.pending, k)
			f.cancel()
		}
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.ctx.Done():
		return nil, ErrClosed
	case <-f.done:
		if !c.drive.canRead() {
			return nil, ErrRejected
		}
		if err := c.status(ctx); err != nil {
			return nil, err
		}
		if f.err != nil {
			return nil, f.err
		}
		if pin {
			return f.data, f.storeErr
		}
		if reused != nil {
			*reused = !f.remote
			return f.data, nil
		}
		c.mu.Lock()
		c.ahead(i)
		c.mu.Unlock()
		return f.data, nil
	}
}

// Only adjacent forward transitions predict a read. Never queue a chain
// of speculative fetches or evict the current block for its successor.
func (c *SmartReader) ahead(i int) {
	prev := c.last
	c.last = i
	if c.clearing || !c.prefetch || prev < 0 || prev+1 != i || i+1 >= len(c.drive.parts) || c.speculative != nil || c.ctx.Err() != nil {
		return
	}
	if c.drive.e != nil && c.drive.e.cfg.LowPower {
		return
	}
	if c.resources != nil {
		s := c.resources.Stats()
		if s.Profile == PowerEco || s.Thermal >= ThermalWarm {
			return
		}
	}
	k := keyOf(c.drive.parts[i+1])
	if c.pending[k] != nil || c.ram.lookup(k) != nil || int64(k.size+c.drive.parts[i].size) > max(c.ram.capacity(), c.disk.limit) {
		return
	}
	if !c.diskMu.TryLock() {
		return
	}
	present := c.disk.entries[k] != nil
	c.diskMu.Unlock()
	if present {
		return
	}
	f := c.start(i + 1)
	f.waiters++
	c.speculative = f
}
func (c *SmartReader) ReadAtContext(ctx context.Context, b []byte, off int64) (int, error) {
	return c.drive.readRange(ctx, b, off, func(ctx context.Context, i int) ([]byte, error) { return c.block(ctx, i, false) })
}

func (c *SmartReader) WriteRange(ctx context.Context, w io.Writer, offset, length int64) error {
	if offset < 0 || length < 0 || offset > c.Size() || length > c.Size()-offset {
		return ErrFile
	}
	for i, p := range c.drive.parts {
		if length == 0 {
			break
		}
		if p.start+int64(p.size) <= offset {
			continue
		}
		b, err := c.block(ctx, i, false)
		if err != nil {
			return err
		}
		start := offset - p.start
		size := min(length, int64(p.size)-start)
		n, err := w.Write(b[start : start+size])
		if err != nil {
			return err
		}
		if int64(n) != size {
			return io.ErrShortWrite
		}
		offset += size
		length -= size
	}
	return nil
}

// Fetch writes the full snapshot to a private staging writer and verifies
// the aggregate SHA-256. The return value counts bytes served by the cache,
// a matching local basis, or an already requested extent. Disk caching is
// best effort. Reopen the same snapshot with the same cache directory after
// an interruption. Only one Fetch or Pin can run per reader at a time.
func (c *SmartReader) Fetch(ctx context.Context, w io.Writer, basis *os.File) (int64, error) {
	c.mu.Lock()
	if c.pinning || c.exporting || c.clearing {
		c.mu.Unlock()
		return 0, ErrBusy
	}
	if err := c.status(ctx); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	c.exporting = true
	c.mu.Unlock()
	c.diskMu.Lock()
	c.disk.hold()
	c.diskMu.Unlock()
	defer func() {
		c.diskMu.Lock()
		c.disk.release()
		c.diskMu.Unlock()
		c.mu.Lock()
		c.exporting = false
		c.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	// Keep the store alive independently while writing to an application
	// writer. The writer may itself close this reader.
	if c.cas != nil {
		if err := c.cas.retain(ctx); err != nil {
			return 0, err
		}
		defer c.cas.release()
	}
	reused, err := c.drive.fetch(ctx, w, basis, c)
	if err == nil && c.cas != nil && c.drive.canRead() {
		_ = c.cas.putManifest(ctx, c.drive.snapshot)
	}
	return reused, err
}

// Pin persists every verified extent and publishes the index only once
// the complete file matches its declared SHA-256.
func (c *SmartReader) Pin(ctx context.Context) error { return c.PinNamed(ctx, "") }

// PinNamed also retains a portable display name in the private cache.
// Never use the label as a trusted path.
func (c *SmartReader) PinNamed(ctx context.Context, name string) error {
	if name != "" && !safeName(name) {
		return ErrFile
	}
	c.mu.Lock()
	if c.pinning || c.exporting || c.clearing {
		c.mu.Unlock()
		return ErrBusy
	}
	if c.dir == "" || c.unique > c.disk.limit {
		c.mu.Unlock()
		return ErrFile
	}
	if err := c.status(ctx); err != nil {
		c.mu.Unlock()
		return err
	}
	c.pinning = true
	c.wg.Add(1)
	c.mu.Unlock()
	defer c.wg.Done()
	defer func() { c.mu.Lock(); c.pinning = false; c.mu.Unlock() }()
	c.diskMu.Lock()
	c.pool.mu.Lock()
	err := c.makeRoom(c.unique - c.disk.used)
	if err == nil {
		c.reservingPin = true
	}
	c.pool.mu.Unlock()
	c.diskMu.Unlock()
	if err != nil {
		return err
	}
	defer func() { c.pool.mu.Lock(); c.reservingPin = false; c.pool.mu.Unlock() }()
	h := sha256.New()
	for i := range c.drive.parts {
		b, err := c.block(ctx, i, true)
		if err != nil {
			return err
		}
		h.Write(b)
	}
	if !c.drive.canRead() {
		return ErrRejected
	}
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if err := c.status(ctx); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), c.drive.sum[:]) || c.disk.used != c.unique {
		return ErrFile
	}
	if name != "" {
		if err := writeCacheFile(filepath.Join(c.dir, "label"), []byte(name)); err != nil {
			return err
		}
	}
	return writeCacheFile(filepath.Join(c.dir, "index"), c.drive.encode())
}

// Clear removes this reader's cached data, including its offline pin.
func (c *SmartReader) Clear() error {
	c.mu.Lock()
	if c.exporting || c.pinning || c.clearing || c.active != 0 {
		c.mu.Unlock()
		return ErrBusy
	}
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return ErrClosed
	}
	c.ram.clear()
	c.last = -1
	c.clearing = true
	c.wg.Add(1)
	c.mu.Unlock()
	defer c.wg.Done()
	defer func() { c.mu.Lock(); c.clearing = false; c.mu.Unlock() }()
	if c.dir == "" {
		return nil
	}
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if err := removeCacheFile(filepath.Join(c.dir, "index")); err != nil {
		return err
	}
	c.pool.mu.Lock()
	defer c.pool.mu.Unlock()
	if err := removeCacheFile(filepath.Join(c.dir, "label")); err != nil {
		return err
	}
	return c.disk.reserve(c.disk.limit, c.dir)
}

func (c *SmartReader) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.cancel()
		c.ram.clear()
		c.mu.Unlock()
		c.wg.Wait()
		c.releaseDisk()
		if c.cas != nil {
			c.cas.release()
		}
		if c.releaseProfile != nil {
			c.releaseProfile()
		}
	})
	return nil
}
