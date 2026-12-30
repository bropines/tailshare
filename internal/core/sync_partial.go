package core

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// SyncPartials is owned by one daemon round on one goroutine. Scan the
// private directory once. Reserve the entire size of each incoming blob,
// including its retained prefix, before writing any additional data.
type SyncPartials struct {
	e                     *Engine
	dir, scope, peer, pin string
	info                  os.FileInfo
	left                  int64
	sizes                 map[string]int64
	held                  map[string]*SyncPartial
}

// SyncPartial holds one sequential blob. Hash already covers Offset bytes.
// Feed each new byte to both Write and Hash, then verify the full digest
// from the approved manifest before publishing any file.
type SyncPartial struct {
	driveResume
	Hash hash.Hash
}

// NewSyncPartials takes the directory reservation until Close. Only the
// daemon may select this directory and the plan's binding (scope).
func NewSyncPartials(ctx context.Context, e *Engine, dir, scope, peer, pin string, quota int64) (*SyncPartials, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !safeName(scope) || peer == "" || !validDigest(pin) || quota < 1 || quota > 1<<40 {
		return nil, ErrFile
	}
	dir, err := partialDir(dir)
	if err != nil || dir == "" || privateDir(dir) != nil {
		return nil, ErrFile
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, ErrFile
	}
	key := dirLockKey(dir)
	if _, busy := writingDirs.LoadOrStore(key, struct{}{}); busy {
		return nil, ErrBusy
	}
	s := &SyncPartials{e: e, dir: dir, scope: scope, peer: peer, pin: pin, info: info, left: quota, sizes: map[string]int64{}, held: map[string]*SyncPartial{}}
	err = walkResumeFiles(ctx, dir, func(name string, n int64) error {
		s.sizes[name] += n
		s.left -= n
		if len(s.sizes) > 4095 || s.left < 0 {
			return ErrFile
		}
		return nil
	})
	if err != nil {
		writingDirs.Delete(key)
		return nil, err
	}
	return s, nil
}

func (s *SyncPartials) filename(name, sha string, size int64) string {
	h := sha256.New()
	for _, v := range []string{"sync-pieces-v1", Fingerprint(s.e.cfg.Certificate), s.scope, s.peer, s.pin, name, sha} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(v))))
		io.WriteString(h, v)
	}
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(size)))
	return "." + hex.EncodeToString(h.Sum(nil)) + ".pieces"
}

func (s *SyncPartials) Open(ctx context.Context, name, sha string, size int64) (*SyncPartial, error) {
	if s.held == nil {
		return nil, os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validSyncBlob(name, sha, size) || size == 0 {
		return nil, ErrFile
	}
	base := s.filename(name, sha, size)
	old, found := s.sizes[base]
	if !found && len(s.sizes) >= 4095 || size > s.left+old {
		return nil, ErrFile
	}
	file := filepath.Join(s.dir, base)
	if _, busy := writing.LoadOrStore(file, true); busy {
		return nil, ErrBusy
	}
	p := &SyncPartial{driveResume: driveResume{path: file, dirInfo: s.info}, Hash: sha256.New()}
	if err := s.e.loadSequential(ctx, &p.driveResume, path.Base(name), size, p.Hash); err != nil {
		if p.File != nil {
			p.File.Close()
		}
		writing.Delete(file)
		return nil, err
	}
	s.left += old - size
	s.sizes[base] = size
	s.held[file] = p
	return p, nil
}

func (p *SyncPartial) Path() string { return p.path }

// Reset rejects an unverified prefix without releasing its reservation.
func (p *SyncPartial) Reset() error {
	if p.File == nil {
		return os.ErrClosed
	}
	if err := p.checkDir(); err != nil {
		return err
	}
	if err := p.File.Truncate(0); err != nil {
		return err
	}
	p.Hash.Reset()
	p.PrefixSHA = digest(nil)
	p.Offset = 0
	p.pieces.Done = 0
	clear(p.pieces.Bits)
	return p.pieces.save(p.path)
}

// Close releases the descriptor while keeping the blob protected against
// concurrent idle cleanup until the whole tree commits or the round ends.
func (p *SyncPartial) Close(discard bool) error {
	if p.File == nil {
		return nil
	}
	err := p.closePayload(discard, true)
	p.pieces.Bits = nil
	return err
}

// Discard accepts only paths returned by this round, after closing the file.
func (s *SyncPartials) Discard(file string) error {
	p := s.held[file]
	if p == nil {
		return ErrFile
	}
	if p.File != nil {
		return ErrBusy
	}
	if err := p.remove(); err != nil {
		return err
	}
	base := filepath.Base(file)
	s.left += s.sizes[base]
	delete(s.sizes, base)
	delete(s.held, file)
	writing.Delete(file)
	return nil
}

func (s *SyncPartials) Close() error {
	if s.held == nil {
		return nil
	}
	var err error
	for file, p := range s.held {
		err = errors.Join(err, p.Close(false))
		writing.Delete(file)
	}
	s.held = nil
	writingDirs.Delete(dirLockKey(s.dir))
	return err
}

// SyncKeep identifies a blob in the newly approved incoming delta.
type SyncKeep struct {
	Name, SHA string
	Size      int64
}

func validSyncBlob(name, sha string, size int64) bool {
	if len(name) > 1024 || !fs.ValidPath(name) || strings.Count(name, "/") >= 32 || !validDigest(sha) || size < 0 || size > 1<<40 {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if !safeName(part) {
			return false
		}
	}
	return true
}

// Prune drops obsolete candidates in this plan's dedicated store after
// both approvals, before opening any payload. A lost final acknowledgement
// may leave a fully staged file that is no longer in the incoming delta.
func (s *SyncPartials) Prune(ctx context.Context, keep []SyncKeep) error {
	if s.held == nil {
		return os.ErrClosed
	}
	if len(s.held) != 0 {
		return ErrBusy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(keep) > 4095 {
		return ErrFile
	}
	retained := make(map[string]bool, len(keep))
	for _, b := range keep {
		if !validSyncBlob(b.Name, b.SHA, b.Size) {
			return ErrFile
		}
		retained[s.filename(b.Name, b.SHA, b.Size)] = true
	}
	for base, size := range s.sizes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if retained[base] {
			continue
		}
		p := driveResume{path: filepath.Join(s.dir, base), dirInfo: s.info}
		if _, busy := writing.LoadOrStore(p.path, true); busy {
			return ErrBusy
		}
		err := p.remove()
		writing.Delete(p.path)
		if err != nil {
			return err
		}
		s.left += size
		delete(s.sizes, base)
	}
	return nil
}

// Bytes reports payload bytes reserved by this round. Before Open, the
// total is the actual payload size and excludes the map sidecars.
func (s *SyncPartials) Bytes() int64 {
	var total int64
	for _, size := range s.sizes {
		total += size
	}
	return total
}
