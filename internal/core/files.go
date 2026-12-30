package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const streamTimeout = 2 * time.Minute

// Do not retain a large per-connection allocation in idle engines.
var buffers = sync.Pool{New: func() any { return new([128 << 10]byte) }}

func releaseBuffer(b *[128 << 10]byte) { clear(b[:]); buffers.Put(b) }

var ErrFile = errors.New("invalid or changed file")

func prepareStorage(c *Config) error {
	if c.MaxFileSize == 0 {
		c.MaxFileSize = 1 << 40
	}
	if c.MaxInboxBytes == 0 {
		c.MaxInboxBytes = 8 << 30
	}
	if c.BytesPerSecond < 0 || c.BytesPerSecond > 1<<40 || c.MaxFileSize > 1<<40 || c.MaxFileSize < 0 || c.MaxInboxBytes < 0 {
		return ErrFile
	}
	if c.ReceiveDir == "" {
		return nil
	}
	if !filepath.IsAbs(c.ReceiveDir) {
		return ErrFile
	}
	if err := os.MkdirAll(c.ReceiveDir, 0700); err != nil {
		return err
	}
	d, err := os.Lstat(c.ReceiveDir)
	if err != nil || !d.IsDir() || (runtime.GOOS != "windows" && d.Mode().Perm()&0022 != 0) {
		return ErrFile
	}
	// Normalize aliases before indexing active writes and reservations.
	c.ReceiveDir, err = filepath.EvalSymlinks(c.ReceiveDir)
	if err != nil {
		return err
	}
	// Only prune SDK partials in this host-designated private inbox.
	entries, err := os.ReadDir(c.ReceiveDir)
	if err != nil {
		return err
	}
	for _, de := range entries {
		name := de.Name()
		if n := piecePayload(name); piecesName(n) {
			path := filepath.Join(c.ReceiveDir, n)
			if _, busy := writing.LoadOrStore(path, true); !busy {
				_ = removeTempMap(path)
				st, err := os.Lstat(path + ".map")
				if os.IsNotExist(err) {
					st, err = os.Lstat(path)
				}
				if err == nil && time.Since(st.ModTime()) > 7*24*time.Hour {
					_, _ = removePieces(path)
				}
				writing.Delete(path)
			}
			continue
		}
		if len(name) == 39 && name[0] == '.' && strings.HasSuffix(name, ".batch") && de.IsDir() {
			if _, err := hex.DecodeString(name[1:33]); err == nil {
				path := filepath.Join(c.ReceiveDir, name)
				if _, busy := writing.LoadOrStore(path, true); !busy {
					_ = os.RemoveAll(path)
					writing.Delete(path)
				}
			}
			continue
		}
		if len(name) == 78 && strings.HasSuffix(name, ".part.writing") {
			name = strings.TrimSuffix(name, ".writing")
		}
		if len(name) != 70 || name[0] != '.' || !strings.HasSuffix(name, ".part") {
			continue
		}
		if _, err := hex.DecodeString(name[1:65]); err != nil {
			continue
		}
		path := filepath.Join(c.ReceiveDir, name)
		if _, busy := writing.LoadOrStore(path, true); busy {
			continue
		}
		recoverPrefix(path)
		if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && time.Since(st.ModTime()) > 7*24*time.Hour {
			_ = os.Remove(path)
		}
		writing.Delete(path)
	}
	return nil
}

// A LAN receiver, tailnet receiver and a retiring engine can all write to
// the same private inbox. Serialize admission only, never the transfer.
// Keep no entry for idle inboxes. Hosts sharing a directory must configure
// the same budget and keep it private to the process.
var inboxBudget = struct {
	sync.Mutex
	written sync.Map // part path -> confirmed bytes, independent of directory scans
	byDir   map[string]map[string]int64
}{byDir: make(map[string]map[string]int64)}

func (e *Engine) reserve(part string, total int64) bool {
	inboxBudget.Lock()
	defer inboxBudget.Unlock()
	dir := e.cfg.ReceiveDir
	files, err := os.ReadDir(dir)
	if err != nil || len(files) >= 4096 || total < 0 {
		return false
	}
	active := inboxBudget.byDir[dir]
	key := filepath.Base(part)
	if _, ok := active[key]; ok {
		return false
	}
	// Snapshot progress before free space. Writes during the scan may
	// temporarily reduce admission, but cannot create extra credit.
	var outstanding int64
	for k, n := range active {
		written, _ := inboxBudget.written.Load(filepath.Join(dir, k))
		done, _ := written.(int64)
		outstanding += max(0, n-done)
	}
	free := freeSpace(dir)
	if free >= 0 {
		free -= (16 << 20) + outstanding
		need := total
		if piecesName(key) {
			// Sparse length includes holes and a directory's size is unrelated
			// to its contents. Only credit the journaled payload on resume.
			if p, err := readMap(part); err == nil && p.Total == total {
				if st, err := os.Lstat(part); err == nil {
					if st.IsDir() {
						need -= p.Done
					} else if st.Mode().IsRegular() {
						need -= min(p.Done, st.Size())
					}
				}
			}
		} else if st, err := os.Lstat(filepath.Join(dir, key)); err == nil && st.Mode().IsRegular() && st.Size() <= total {
			need -= st.Size()
		}
		if need > free {
			return false
		}
	}
	left := e.cfg.MaxInboxBytes
	for _, n := range active {
		if n > left {
			return false
		}
		left -= n
	}
	count := len(active)
	for _, de := range files {
		// A journal can be renamed between ReadDir and Info. Active
		// payloads already have a reservation; never stat their snapshots.
		if base := piecePayload(de.Name()); base != de.Name() && piecesName(base) {
			if _, live := active[base]; live {
				continue
			}
			if base == key {
				if st, err := de.Info(); err == nil && st.Mode().IsRegular() && st.Size() <= 65536 {
					continue
				}
			}
		}
		if de.Name() == key {
			continue
		}
		if _, ok := active[de.Name()]; ok {
			continue
		}
		st, err := de.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false
		}
		count++
		if st.IsDir() {
			err = filepath.WalkDir(filepath.Join(dir, de.Name()), func(_ string, d os.DirEntry, err error) error {
				if os.IsNotExist(err) {
					return nil
				}
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}
				info, err := d.Info()
				if os.IsNotExist(err) {
					return nil
				}
				if err != nil || !info.Mode().IsRegular() || info.Size() > left {
					return ErrFile
				}
				left -= info.Size()
				return nil
			})
			if err != nil {
				return false
			}
		} else if st.Mode().IsRegular() {
			if st.Size() > left {
				return false
			}
			left -= st.Size()
		}
	}
	if total > left || count >= 4096 {
		return false
	}
	if active == nil {
		active = make(map[string]int64)
		inboxBudget.byDir[dir] = active
	}
	active[key] = total
	return true
}

func (e *Engine) release(part string) {
	inboxBudget.Lock()
	defer inboxBudget.Unlock()
	active := inboxBudget.byDir[e.cfg.ReceiveDir]
	delete(active, filepath.Base(part))
	inboxBudget.written.Delete(part)
	if len(active) == 0 {
		delete(inboxBudget.byDir, e.cfg.ReceiveDir)
	}
}

func validFile(m message, limit int64) bool {
	if m.Total < 0 || m.Total > limit || m.Size != 0 || m.Name == "" || len(m.Name) > 240 || strings.TrimSpace(m.Name) != m.Name || m.Name == "." || m.Name == ".." || strings.ContainsAny(m.Name, "/\\:*?\"<>|") || !utf8.ValidString(m.Name) {
		return false
	}
	for _, r := range m.Name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	if len(m.MIME) > 128 || strings.ContainsAny(m.MIME, "\r\n\t; *") {
		return false
	}
	media, _, err := mime.ParseMediaType(m.MIME)
	if err != nil || !strings.Contains(media, "/") || media != m.MIME || strings.HasPrefix(media, "image/") != (m.Kind == "image") {
		return false
	}
	if m.ResumeKey != "" {
		return m.Chunks && m.SHA256 == "" && validDigest(m.ResumeKey)
	}
	return validDigest(m.SHA256)
}
func validDigest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && s == strings.ToLower(s)
}

func (e *Engine) fileHash(ctx context.Context, r io.Reader) (string, error) {
	h := sha256.New()
	if err := e.hashReader(ctx, r, h); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (e *Engine) hashReader(ctx context.Context, r io.Reader, dst io.Writer) error {
	// Share the hash worker in block-sized quanta so a long final verification
	// cannot starve the next send or ignore a thermal change.
	budget := e.cfg.Resources
	if budget == nil {
		return e.hashPart(ctx, r, dst)
	}
	part := io.LimitedReader{R: r}
	for {
		if err := budget.hash(ctx, e.ctx); err != nil {
			return err
		}
		part.N = chunkSize
		err := e.hashPart(ctx, &part, dst)
		budget.releaseHash()
		if err != nil || part.N != 0 {
			return err
		}
	}
}

func (e *Engine) hashPart(ctx context.Context, r io.Reader, dst io.Writer) error {
	buf := buffers.Get().(*[128 << 10]byte)
	defer releaseBuffer(buf)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.ctx.Err() != nil {
			return ErrClosed
		}
		n, err := r.Read(buf[:])
		if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
			return writeErr
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type blockDigest [sha256.Size]byte

const maxBlockHashes = (1 << 20) / sha256.Size

// Hash the same bytes for the offer and its aligned chunks. A 1 MiB index
// covers the first 128 GiB. Never share it across offers or with the receiver.
func (s *source) hashFile(ctx context.Context, e *Engine) (string, error) {
	size := s.info.Size()
	s.hashes = make([]blockDigest, min(maxBlockHashes, (size+chunkSize-1)/chunkSize))
	whole := sha256.New()
	input := &io.LimitedReader{R: s.file, N: size}
	if size > chunkSize {
		part := sha256.New()
		both := io.MultiWriter(whole, part)
		for i := range s.hashes {
			part.Reset()
			block := &io.LimitedReader{R: input, N: min(input.N, chunkSize)}
			if err := e.hashReader(ctx, block, both); err != nil {
				return "", err
			}
			if block.N != 0 {
				return "", ErrFile
			}
			part.Sum(s.hashes[i][:0])
		}
	}
	if input.N > 0 || size == 0 {
		if err := e.hashReader(ctx, input, whole); err != nil {
			return "", err
		}
		if input.N != 0 {
			return "", ErrFile
		}
	}
	if len(s.hashes) == 1 {
		whole.Sum(s.hashes[0][:0])
	}
	return hex.EncodeToString(whole.Sum(nil)), nil
}

func (s source) blockHash(ctx context.Context, e *Engine, f *os.File, b block) (string, error) {
	// The batch manifest already hashes an entire one-block file.
	// Recheck resume candidates against the current source, even on a hit.
	if s.batchHash != "" && !s.probe && b.offset == 0 && b.n == s.info.Size() {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if e.ctx.Err() != nil {
			return "", ErrClosed
		}
		return s.batchHash, nil
	}
	i := b.offset / chunkSize
	if s.file == f && b.offset >= 0 && b.offset%chunkSize == 0 && i < int64(len(s.hashes)) &&
		b.n == min(chunkSize, s.info.Size()-b.offset) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if e.ctx.Err() != nil {
			return "", ErrClosed
		}
		return hex.EncodeToString(s.hashes[i][:]), nil
	}
	return e.fileHash(ctx, io.NewSectionReader(f, b.offset, b.n))
}

// SendFile proposes a regular file with a resume key or legacy checksum. Repeating a failed send requests fresh consent.
func (e *Engine) SendFile(ctx context.Context, peer, path, name, media string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > e.cfg.MaxFileSize {
		return ErrFile
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return ErrFile
	}
	return e.SendOpenFile(ctx, peer, f, name, media)
}

// SendOpenFile sends from a descriptor already verified by the host. It reads
// from offset zero and changes the seek position. The caller retains ownership.
func (e *Engine) SendOpenFile(ctx context.Context, peer string, f *os.File, name, media string) error {
	return e.sendOpenFile(ctx, peer, f, name, media, e.cfg.DisableFastFiles, "")
}

// SendOpenFilePrehashed computes SHA-256 before the offer for this call only.
// As with SendOpenFile, the caller retains ownership of f.
func (e *Engine) SendOpenFilePrehashed(ctx context.Context, peer string, f *os.File, name, media string) error {
	return e.sendOpenFile(ctx, peer, f, name, media, true, "")
}

// SendSnapshot uses a stable local version ID when a private staging file
// is recreated for each attempt. Only the derived hint crosses the wire.
// The authenticated transfer still computes and checks the actual SHA-256.
func (e *Engine) SendSnapshot(ctx context.Context, peer string, f *os.File, name, media, version string) error {
	if version == "" || len(version) > 256 {
		return ErrFile
	}
	return e.sendOpenFile(ctx, peer, f, name, media, e.cfg.DisableFastFiles, version)
}

func (e *Engine) sendOpenFile(ctx context.Context, peer string, f *os.File, name, media string, legacy bool, hint string) error {
	ctx = e.bind(ctx, peer)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > e.cfg.MaxFileSize {
		return ErrFile
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if name == "" {
		name = filepath.Base(f.Name())
	}
	if media == "" {
		media = mime.TypeByExtension(filepath.Ext(name))
	}
	media = strings.ToLower(strings.TrimSpace(strings.SplitN(media, ";", 2)[0]))
	if media == "" {
		media = "application/octet-stream"
	}
	kind := "file"
	if strings.HasPrefix(media, "image/") {
		kind = "image"
	}
	id, err := newID()
	if err != nil {
		return err
	}
	queued, fromQueue := ctx.Value(queuedKey{}).(queuedSend)
	if fromQueue {
		if queued.job.Pin != ctx.Value(expectedPin{}) || queued.job.Peer != peer {
			return ErrUntrusted
		}
		id = queued.job.Operation
	}
	m := message{ID: id, Name: name, Kind: kind, MIME: media, Total: info.Size()}
	src := source{file: f, info: info}
	m.Chunks = true
	// A resume hint never authorizes publication. The receiver checks the whole
	// file against the final digest even when reusing an existing prefix.
	m.ResumeKey = digest([]byte(fmt.Sprintf("%s\x00%d\x00%d", name, m.Total, info.ModTime().UnixNano())))
	if hint != "" {
		m.ResumeKey = digest([]byte(fmt.Sprintf("snapshot/%q/%d/%q", name, m.Total, hint)))
	}
	if !validFile(m, e.cfg.MaxFileSize) {
		return ErrFile
	}
	ctx = e.withUpload(ctx, peer, m)
	if !legacy {
		err = e.exchange(ctx, peer, "POST", fastOffers, &m, "accepted")
		if err != nil && err != errLegacyOffer {
			return err
		}
		legacy = err == errLegacyOffer
	}
	if legacy {
		m.ResumeKey = ""
		ev := (&offer{peer: peer, meta: m, localID: id}).event("hashing")
		ev.Outgoing = true
		ev.Tag, _ = ctx.Value(tagKey{}).(string)
		e.mu.Lock()
		if e.ctx.Err() == nil {
			e.cfg.Event(ev)
		}
		e.mu.Unlock()
		m.SHA256, err = src.hashFile(ctx, e)
		if err != nil {
			return err
		}
		if fromQueue {
			if m.SHA256 != queued.job.SHA256 {
				return ErrFile
			}
			*queued.offered = true
		}
		if err = e.exchange(ctx, peer, "POST", offers, &m, "accepted"); err != nil {
			return err
		}
	}
	after, err := f.Stat()
	if err != nil || after.Size() != m.Total || !after.ModTime().Equal(info.ModTime()) {
		if m.Chunks {
			e.stopUpload(ctx, peer, id)
		}
		return ErrFile
	}
	if m.Chunks {
		return e.sendChunks(ctx, peer, m, []source{src}, []entry{{Name: name, MIME: media, Total: m.Total, SHA256: m.SHA256}})
	}
	return e.request(ctx, peer, "PUT", files+id, &m, "delivered", f)
}

// Cancel interrupts an incoming transfer. To stop a send, cancel its context.
func (e *Engine) Cancel(id string) error { return e.cancelIncoming(id, false) }

// CancelAndDiscard interrupts an incoming transfer and asks its writer to
// delete the partial before reporting cancellation. Unaccepted offers never
// acquire ownership of a partial. Cancel and Close retain resumable data.
func (e *Engine) CancelAndDiscard(id string) error { return e.cancelIncoming(id, true) }

func (e *Engine) cancelIncoming(id string, discard bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for wire, o := range e.pending {
		if o.localID != id {
			continue
		}
		if o.abort != nil {
			o.cancelled = true
			o.discard = o.discard || discard
			o.abort()
			return nil
		}
		delete(e.pending, wire)
		o.timer.Stop()
		if !o.accepted {
			o.decision <- false
		}
		e.cfg.Event(o.event("cancelled"))
		return nil
	}
	return ErrOffer
}

func (e *Engine) partPath(o *offer) string {
	// Never build a path from the display name. Scope partials to both
	// authenticated identities as well as the content.
	pin := o.pin
	if pin == "" {
		pin = e.cfg.Pin(o.peer)
	}
	identity := o.meta.SHA256
	if o.meta.ResumeKey != "" {
		identity = "fast:" + o.meta.ResumeKey
	}
	key := digest([]byte(Fingerprint(e.cfg.Certificate) + "\x00" + o.peer + "\x00" + pin + "\x00" + identity))
	return filepath.Join(e.cfg.ReceiveDir, "."+key+".part")
}
func (e *Engine) resumeOffset(o *offer) int64 {
	info, err := os.Lstat(e.partPath(o))
	if err != nil || !info.Mode().IsRegular() || info.Size() > o.meta.Total {
		return 0
	}
	return info.Size()
}

type meter struct {
	r      io.Reader
	conn   net.Conn
	emit   func(Event)
	event  Event
	sample speedSample
}

func (m *meter) Read(b []byte) (int, error) {
	if len(b) > 128<<10 {
		b = b[:128<<10]
	}
	m.conn.SetDeadline(time.Now().Add(streamTimeout))
	if m.sample.start.IsZero() {
		m.sample = speedSample{start: time.Now(), base: m.event.Done}
	}
	n, err := m.r.Read(b)
	m.event.Done += int64(n)
	if n > 0 && m.sample.update(&m.event) {

		m.emit(m.event)
	}
	return n, err
}

func (e *Engine) uploadReader(ctx context.Context, c net.Conn, f *os.File, peer string, m message) io.Reader {
	ev := Event{Type: "progress", Outgoing: true, Kind: m.Kind, PeerID: peer, ID: m.ID, Name: m.Name, MIME: m.MIME, Total: m.Total, Done: m.Offset}
	ev.Tag, _ = ctx.Value(tagKey{}).(string)
	return &meter{r: paced{ctx, e, io.LimitReader(f, m.Total-m.Offset), nil}, conn: c, emit: func(p Event) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.ctx.Err() == nil {
			e.cfg.Event(p)
		}
	}, event: ev}
}

// A profile restart may create a new engine before an old write has unwound.
var writing sync.Map

func (e *Engine) receiveFile(peer, id string, r io.Reader, length int64, c net.Conn) (result error) {
	e.mu.Lock()
	if !e.payloadAllowedLocked(peer, id) {
		e.mu.Unlock()
		return ErrRejected
	}
	o := e.pending[id]
	if o == nil || o.peer != peer || o.pin != e.cfg.Pin(peer) || !o.accepted || o.abort != nil || e.ctx.Err() != nil || (o.meta.Kind != "file" && o.meta.Kind != "image") || !o.timer.Stop() {
		e.mu.Unlock()
		return ErrOffer
	}
	ctx, stop := context.WithCancel(e.ctx)
	o.abort = stop
	interrupt := context.AfterFunc(ctx, func() { c.Close() })
	e.mu.Unlock()
	defer stop()
	defer interrupt()
	part := e.partPath(o)
	owned := false
	defer func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if owned {
			if o.discard {
				_, _ = removePartial(part)
			}
			writing.Delete(part)
		}
		if e.pending[id] == o {
			delete(e.pending, id)
			kind := "failed"
			if o.cancelled {
				kind = "cancelled"
			}
			e.cfg.Event(o.event(kind))
		}
	}()

	if _, loaded := writing.LoadOrStore(part, true); loaded {
		return ErrBusy
	}
	owned = true
	if !e.reserve(part, o.meta.Total) {
		return ErrBusy
	}
	defer e.release(part)
	offset := e.resumeOffset(o)
	if length != o.meta.Total-offset {
		return ErrFile
	}
	flags := os.O_RDWR
	if offset == 0 {
		if err := os.Remove(part); err != nil && !os.IsNotExist(err) {
			return err
		}
		flags |= os.O_CREATE | os.O_EXCL
	}
	var prior os.FileInfo
	var err error
	if offset > 0 {
		prior, err = os.Lstat(part)
		if err != nil || !prior.Mode().IsRegular() || prior.Size() != offset {
			return ErrFile
		}
	}
	f, err := os.OpenFile(part, flags, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if prior != nil {
		actual, statErr := f.Stat()
		if statErr != nil || !os.SameFile(prior, actual) || actual.Size() != offset {
			return ErrFile
		}
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	c.SetDeadline(time.Now().Add(streamTimeout))
	ev := o.event("progress")
	ev.Done = offset
	reader := &meter{r: r, conn: c, event: ev, emit: func(ev Event) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.pending[id] == o && !o.cancelled {
			e.cfg.Event(ev)
		}
	}}
	buf := buffers.Get().(*[128 << 10]byte)
	n, err := io.CopyBuffer(f, reader, buf[:])
	releaseBuffer(buf)
	if err != nil || n != length {
		return ErrFile
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	sum, err := e.fileHash(ctx, f)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if e.cfg.MarkFile != nil && e.cfg.MarkFile(part) != nil {
		return ErrFile
	}
	if sum != o.meta.SHA256 {
		os.Remove(part)
		return ErrFile
	}
	allowed := e.admits(o)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !allowed || ctx.Err() != nil || e.pending[id] != o || e.cfg.Pin(peer) != o.pin {
		return ErrClosed
	}
	dst := filepath.Join(e.cfg.ReceiveDir, o.localID+".bin")
	if err = os.Rename(part, dst); err != nil {
		return err
	}
	delete(e.pending, id)
	got := o.event("received")
	got.Path = dst
	got.Done = got.Total
	e.cfg.Event(got)
	return nil
}
