package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	drivePath  = "/v5/drive/"
	minExtent  = 256 << 10
	maxExtent  = 4 << 20
	maxExtents = 262144
	maxIndex   = 32 + 36*maxExtents
)

type extent struct {
	start int64
	size  int
	hash  [32]byte
}
type snapshot struct {
	parts []extent
	total int64
	sum   [32]byte
}

// Gear rolling hash. Skip the minimum, bias cuts towards 1 MiB and force
// a boundary at 4 MiB. The table is deterministic across architectures.
var gear = func() (g [256]uint64) {
	var x uint64 = 1
	for i := range g {
		x = x*6364136223846793005 + 1442695040888963407
		g[i] = x
	}
	return
}()

func cut(b []byte) int {
	var h uint64
	// Split at the target size to keep the mask constant within each loop.
	i := minExtent - 1
	for ; i < min(len(b), 1<<20); i++ {
		h = h*2 + gear[b[i]]
		if h&((1<<21)-1) == 0 {
			return i + 1
		}
	}
	for ; i < len(b); i++ {
		h = h*2 + gear[b[i]]
		if h&((1<<19)-1) == 0 {
			return i + 1
		}
	}
	return len(b)
}
func scanSnapshot(ctx context.Context, f *os.File) (snapshot, error) {
	return scanSnapshotWith(ctx, f, nil)
}

// visit borrows the current FastCDC extent only until it returns.
func scanSnapshotWith(ctx context.Context, f *os.File, visit func(cacheKey, []byte) error) (snapshot, error) {
	var s snapshot
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<40 {
		return s, ErrFile
	}
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, st.Size()), int(min(st.Size(), maxExtent)))
	h := sha256.New()
	for s.total < st.Size() {
		if err := ctx.Err(); err != nil {
			return snapshot{}, err
		}
		if len(s.parts) >= maxExtents {
			return snapshot{}, ErrFile
		}
		p, err := r.Peek(int(min(maxExtent, st.Size()-s.total)))
		if err != nil {
			return snapshot{}, err
		}
		n := cut(p)
		h.Write(p[:n])
		part := extent{s.total, n, sha256.Sum256(p[:n])}
		if visit != nil {
			if err := visit(keyOf(part), p[:n]); err != nil {
				return snapshot{}, err
			}
		}
		s.parts = append(s.parts, part)
		s.total += int64(n)
		r.Discard(n)
	}
	copy(s.sum[:], h.Sum(nil))
	after, err := f.Stat()
	if err != nil || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return snapshot{}, ErrFile
	}
	return s, nil
}
func (s snapshot) encode() []byte {
	b := make([]byte, 32, 32+36*len(s.parts))
	copy(b, s.sum[:])
	for _, p := range s.parts {
		b = binary.BigEndian.AppendUint32(b, uint32(p.size))
		b = append(b, p.hash[:]...)
	}
	return b
}
func parseIndex(b []byte, limit int64) (snapshot, error) {
	var s snapshot
	if len(b) < 32 || len(b) > maxIndex || (len(b)-32)%36 != 0 {
		return s, ErrProtocol
	}
	copy(s.sum[:], b)
	for b = b[32:]; len(b) > 0; b = b[36:] {
		n := int(binary.BigEndian.Uint32(b))
		if n < 1 || n > maxExtent || n < minExtent && len(b) > 36 || s.total+int64(n) > limit {
			return snapshot{}, ErrFile
		}
		s.parts = append(s.parts, extent{s.total, n, [32]byte(b[4:36])})
		s.total += int64(n)
	}
	return s, nil
}

// Drive serves an indexed open file. The owner retains the handle and may
// revoke access by closing it. No path or directory listing crosses the wire.
type Drive struct {
	snapshot
	file  *os.File
	acl   map[string]string
	index []byte
	id    string
}

func NewDrive(ctx context.Context, f *os.File, allowed map[string]string) (*Drive, error) {
	if len(allowed) == 0 {
		return nil, ErrUntrusted
	}
	d := &Drive{file: f, acl: map[string]string{}}
	for peer, pin := range allowed {
		if peer == "" || len(pin) != 64 {
			return nil, ErrUntrusted
		}
		d.acl[peer] = pin
	}
	s, err := scanSnapshot(ctx, f)
	if err != nil {
		return nil, err
	}
	d.snapshot = s
	d.index = s.encode()
	d.id = digest(d.index)
	return d, nil
}
func (d *Drive) ID() string { return d.id }
func (e *Engine) serveDrive(c net.Conn, peer, pin, path string) {
	d := e.cfg.Drive
	id, key, ok := strings.Cut(path, "/")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, 5*time.Minute)
	defer cancel()
	var data []byte
	var publication *catalog
	if d == nil || id != d.id || d.acl[peer] != pin {
		var done func()
		publication, d, data, done = e.catalogRequest(c, peer, pin, id, key)
		if done == nil {
			return
		}
		defer done()
		cancelScope := context.AfterFunc(publication.ctx, cancel)
		defer cancelScope()
		if publication.ctx.Err() != nil {
			return
		}
	} else if !e.driveAllowed(peer, pin, "drive-publish", "", true) || !e.driveAllowed(peer, pin, "drive", id, true) {
		return
	}
	// Match Fast Send lock order: reserve memory before an upload
	// slot so pressure delays the request without starving the writer.
	var part *extent
	if d != nil {
		if d.total > e.cfg.MaxFileSize {
			return
		}
		data = d.index
		if key != "index" {
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(d.parts) {
				return
			}
			part = &d.parts[i]
			if r := e.cfg.Resources; r != nil {
				data, err = r.buffer(ctx, e.ctx, int64(part.size), false)
				if err != nil {
					return
				}
				defer r.put(data)
			}
		}
	}
	release, err := e.uploads.acquire(ctx, e.cfg.MaxStreams, false)
	if err != nil {
		return
	}
	defer release()
	if r := e.cfg.Resources; r != nil {
		if err := r.acquireUpload(ctx, e.ctx, false); err != nil {
			return
		}
		defer r.releaseUpload()
	}
	if ctx.Err() != nil || e.cfg.Pin(peer) != pin {
		return
	}
	if part != nil {
		if e.cfg.Resources == nil {
			data = make([]byte, part.size)
		}
		if _, err = d.file.ReadAt(data, part.start); err != nil || sha256.Sum256(data) != part.hash {
			return
		}
	}
	if d != nil {
		if _, err := d.file.Stat(); err != nil {
			return
		}
	}
	// The file provider and storage may have blocked since the first check.
	// Revalidate the original publication, even if a new one has replaced it.
	root := ""
	if publication != nil {
		root = publication.root
	}
	if !e.driveAllowed(peer, pin, "drive-publish", root, true) || !e.driveAllowed(peer, pin, "drive", id, true) {
		return
	}
	if ctx.Err() != nil || publication != nil && publication.ctx.Err() != nil || e.cfg.Pin(peer) != pin {
		return
	}
	c.SetDeadline(time.Now().Add(5 * time.Minute))
	if _, err := fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", len(data)); err != nil {
		return
	}
	io.Copy(c, paced{ctx, e, bytes.NewReader(data), nil})
}

type drivePeer struct{ id, pin string }
type RemoteDrive struct {
	snapshot
	e     *Engine
	id    string
	peers []drivePeer
	next  atomic.Uint64
	slots uploadSlots
}

func (r *RemoteDrive) Size() int64    { return r.total }
func (r *RemoteDrive) SHA256() string { return fmt.Sprintf("%x", r.sum) }
func (r *RemoteDrive) get(ctx context.Context, p drivePeer, key string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	stop := context.AfterFunc(r.e.ctx, cancel)
	defer stop()
	if r.e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	if r.e.cfg.Pin(p.id) != p.pin {
		return nil, ErrUntrusted
	}
	if !r.e.driveAllowed(p.id, p.pin, "drive", r.id, false) {
		return nil, ErrRejected
	}
	raw, err := r.e.cfg.Dial(ctx, p.id)
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	abort := context.AfterFunc(ctx, func() { raw.Close() })
	defer abort()
	raw.SetDeadline(time.Now().Add(ioTimeout))
	c, err := r.e.secure(ctx, raw, p.id, false)
	if err != nil {
		return nil, err
	}
	// Recheck after dial and TLS before disclosing the snapshot ID.
	if !r.e.driveAllowed(p.id, p.pin, "drive", r.id, false) {
		return nil, ErrRejected
	}
	if digest(c.ConnectionState().PeerCertificates[0].Raw) != p.pin || r.e.cfg.Pin(p.id) != p.pin {
		return nil, ErrUntrusted
	}
	c.SetDeadline(time.Now().Add(5 * time.Minute))
	if _, err = fmt.Fprintf(c, "GET %s%s/%s HTTP/1.1\r\nHost: tailshare\r\nConnection: close\r\n\r\n", drivePath, r.id, key); err != nil {
		return nil, err
	}
	lim := &io.LimitedReader{R: c, N: 8192}
	res, err := http.ReadResponse(bufio.NewReader(lim), nil)
	if err != nil || res.StatusCode != 200 || res.ContentLength < 0 || res.ContentLength > int64(limit) || len(res.TransferEncoding) > 0 {
		return nil, ErrProtocol
	}
	lim.N = int64(limit)
	b := make([]byte, res.ContentLength)
	_, err = io.ReadFull(res.Body, b)
	if err == nil && !r.e.driveAllowed(p.id, p.pin, "drive", r.id, false) {
		return nil, ErrRejected
	}
	if err == nil && r.e.cfg.Pin(p.id) != p.pin {
		return nil, ErrUntrusted
	}
	return b, err
}

// OpenDrive requires a trusted snapshot ID supplied by the user. Peers
// cannot influence the set of mirrors or redirect the client.
func (e *Engine) OpenDrive(ctx context.Context, id string, peers ...string) (*RemoteDrive, error) {
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" || len(peers) == 0 || len(peers) > 16 {
		return nil, ErrProtocol
	}
	r := &RemoteDrive{e: e, id: id}
	seen := map[string]bool{}
	for _, p := range peers {
		pin := e.targetPin(ctx, p)
		if len(pin) != 64 || seen[pin] {
			return nil, ErrUntrusted
		}
		seen[pin] = true
		r.peers = append(r.peers, drivePeer{p, pin})
	}
	var last error
	for _, p := range r.peers {
		b, err := r.get(ctx, p, "index", maxIndex)
		if err != nil {
			last = err
			continue
		}
		if digest(b) != id {
			last = ErrProtocol
			continue
		}
		r.snapshot, err = parseIndex(b, min(e.cfg.MaxFileSize, e.cfg.MaxInboxBytes))
		if err != nil {
			return nil, err
		}
		return r, nil
	}
	return nil, last
}
func (r *RemoteDrive) block(ctx context.Context, i int) ([]byte, error) {
	release, err := r.slots.acquire(ctx, min(4, r.e.cfg.MaxStreams), false)
	if err != nil {
		return nil, err
	}
	defer release()
	p := r.parts[i]
	start := int((r.next.Add(1) - 1) % uint64(len(r.peers)))
	var last error
	for j := range r.peers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		attempt := ctx
		var cancel context.CancelFunc
		if j+1 < len(r.peers) {
			attempt, cancel = context.WithTimeout(ctx, 10*time.Second)
		}
		b, err := r.get(attempt, r.peers[(start+j)%len(r.peers)], strconv.Itoa(i), p.size)
		if cancel != nil {
			cancel()
		}
		if err != nil {
			last = err
			continue
		}
		if len(b) == p.size && sha256.Sum256(b) == p.hash {
			return b, nil
		}
		last = ErrFile
	}
	return nil, last
}
func (r *RemoteDrive) ReadAtContext(ctx context.Context, b []byte, off int64) (int, error) {
	return r.readRange(ctx, b, off, r.block)
}

// CachedReader shares verified immutable extents between overlapping reads.
// The cache lives only for this reader and retains at most two extents.
func (r *RemoteDrive) CachedReader() *DriveReader {
	c := &DriveReader{drive: r}
	if r.e != nil && r.e.cfg.Resources != nil && r.e.cfg.Resources.limits.DriveRAMBytes > 0 {
		c.ram = newRAM(2*maxExtent, r.e.cfg.Resources)
		c.ram.maxEntries = 2
	}
	return c
}

type DriveReader struct {
	ram   *ramTier
	drive *RemoteDrive
	mu    sync.Mutex
	slots [2]struct {
		index int
		data  []byte
	}
}

func (c *DriveReader) Size() int64 { return c.drive.Size() }
func (c *DriveReader) ReadAtContext(ctx context.Context, b []byte, off int64) (int, error) {
	return c.drive.readRange(ctx, b, off, c.readBlock)
}
func (c *DriveReader) readBlock(ctx context.Context, i int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.drive.e.ctx.Err() != nil {
		return nil, ErrClosed
	}
	if !c.drive.canRead() {
		return nil, ErrRejected
	}
	if c.ram != nil {
		k := keyOf(c.drive.parts[i])
		if hit := c.ram.lookup(k); hit != nil {
			return hit.data, nil
		}
		b, err := c.drive.block(ctx, i)
		if err == nil {
			c.ram.retain(k, b)
		}
		return b, err
	}
	c.mu.Lock()
	slot := &c.slots[i%2]
	if slot.index == i && slot.data != nil {
		data := slot.data
		c.mu.Unlock()
		return data, nil
	}
	c.mu.Unlock()
	b, err := c.drive.block(ctx, i)
	if err == nil {
		c.mu.Lock()
		slot.index, slot.data = i, b
		c.mu.Unlock()
	}
	return b, err
}

func (r *RemoteDrive) readRange(ctx context.Context, b []byte, off int64, read func(context.Context, int) ([]byte, error)) (int, error) {
	if off < 0 {
		return 0, ErrFile
	}
	i := sort.Search(len(r.parts), func(i int) bool { p := r.parts[i]; return p.start+int64(p.size) > off })
	n := 0
	for n < len(b) {
		if i == len(r.parts) {
			return n, io.EOF
		}
		data, err := read(ctx, i)
		if err != nil {
			return n, err
		}
		k := copy(b[n:], data[off-r.parts[i].start:])
		off += int64(k)
		n += k
		i++
	}
	return n, nil
}
func (r *RemoteDrive) ReadAt(b []byte, off int64) (int, error) {
	return r.ReadAtContext(r.e.ctx, b, off)
}

// Fetch writes verified chunks in order to a private staging writer. A
// successful return also verifies the whole-file hash. Never publish earlier.
// Optional basis is read-only and stays local. Return value counts reused bytes.
func (r *RemoteDrive) Fetch(ctx context.Context, w io.Writer, basis *os.File) (int64, error) {
	return r.fetch(ctx, w, basis, nil)
}

func (r *RemoteDrive) fetch(ctx context.Context, w io.Writer, basis *os.File, cache *SmartReader) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	window := 1
	if r.e != nil {
		stop := context.AfterFunc(r.e.ctx, cancel)
		defer stop()
		if r.e.ctx.Err() != nil {
			return 0, ErrClosed
		}
		window = min(4, r.e.cfg.MaxStreams, r.e.cfg.Resources.streamLimit())
		if !r.canRead() {
			return 0, ErrRejected
		}
	} else if cache == nil {
		return 0, ErrClosed
	}
	local := map[[32]byte]extent{}
	if basis != nil {
		s, err := scanSnapshot(ctx, basis)
		if err != nil {
			return 0, err
		}
		for _, p := range s.parts {
			local[p.hash] = p
		}
	}
	h := sha256.New()
	dest := io.MultiWriter(w, h)
	var reused int64
	type result struct {
		data  []byte
		local bool
		err   error
	}
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	// One future per distinct in-flight chunk. Repeated extents share a
	// read without retaining any payload after the last reference is written.
	type future struct {
		result
		refs  int
		ready chan struct{}
	}
	pending := make(map[[32]byte]*future)
	queue := make([]*future, window)
	launch := func(i int) {
		key := r.parts[i].hash
		if f := pending[key]; f != nil {
			f.refs++
			queue[i%window] = f
			return
		}
		f := &future{refs: 1, ready: make(chan struct{})}
		pending[key] = f
		queue[i%window] = f
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(f.ready)
			p := r.parts[i]
			if old, ok := local[p.hash]; ok && old.size == p.size {
				b := make([]byte, p.size)
				if _, err := basis.ReadAt(b, old.start); err == nil && sha256.Sum256(b) == p.hash {
					if cache != nil && cache.cas != nil && ctx.Err() == nil && r.canRead() {
						_ = cache.cas.put(ctx, keyOf(p), b)
					}
					f.result = result{data: b, local: true}
					return
				}
			}
			if cache != nil {
				f.data, f.err = cache.readBlock(ctx, i, false, &f.local)
				return
			}
			b, err := r.block(ctx, i)
			f.result = result{data: b, err: err}
		}()
	}
	for i := 0; i < min(window, len(r.parts)); i++ {
		launch(i)
	}
	for i := range r.parts {
		f := queue[i%window]
		<-f.ready
		v := f.result
		f.refs--
		if f.refs == 0 {
			delete(pending, r.parts[i].hash)
		} else {
			v.local = true
		}
		if len(v.data) != r.parts[i].size && v.err == nil {
			return reused, ErrFile
		}
		if v.err != nil {
			return reused, v.err
		}
		if err := ctx.Err(); err != nil {
			return reused, err
		}
		if r.e != nil && !r.canRead() {
			return reused, ErrRejected
		}
		if _, err := dest.Write(v.data); err != nil {
			return reused, err
		}
		if v.local {
			reused += int64(len(v.data))
		}
		if i+window < len(r.parts) {
			launch(i + window)
		}
	}
	if !bytes.Equal(h.Sum(nil), r.sum[:]) {
		return reused, ErrFile
	}
	if !r.canRead() {
		return reused, ErrRejected
	}
	return reused, ctx.Err()
}

// WriteRange streams a verified slice without downloading unrelated extents.
func (r *RemoteDrive) WriteRange(ctx context.Context, w io.Writer, offset, length int64) error {
	if offset < 0 || length < 0 || offset > r.total || length > r.total-offset {
		return ErrFile
	}
	for i, p := range r.parts {
		if length == 0 {
			break
		}
		if p.start+int64(p.size) <= offset {
			continue
		}
		b, err := r.block(ctx, i)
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
