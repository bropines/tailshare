package core

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// A sequential Drive upload uses the same piece map, reservation and idle
// cleanup as Partial v2. Bits are only candidates. The authenticated sender
// must compare the actual prefix hash before skipping bytes, and commit
// still requires a separate check of the complete file.
type driveResume struct {
	File      *os.File
	Offset    int64
	PrefixSHA string // digest at open, before any new writes
	path      string
	dirInfo   os.FileInfo
	pieces    pieceMap
}

func (e *Engine) driveResumePath(g *writeGrant, o DriveWriteOffer, version string) string {
	h := sha256.New()
	for _, s := range []string{"drive-pieces-v1", Fingerprint(e.cfg.Certificate), g.Dir, o.PeerID, o.Pin, o.Share, o.Name, o.Previous, version} {
		// Encode lengths explicitly. A local path or an application-defined
		// identifier need not be a valid UTF-8 string.
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(s))))
		io.WriteString(h, s)
	}
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(o.Size)))
	return filepath.Join(g.ResumeDir, "."+hex.EncodeToString(h.Sum(nil))+".pieces")
}

func (p *driveResume) checkDir() error {
	dir := filepath.Dir(p.path)
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || !os.SameFile(st, p.dirInfo) {
		return ErrFile
	}
	return privateDir(dir)
}

// One owner per private resume directory, even across engines. This makes
// checking the combined payload quota and reserving the next file atomic.
func (e *Engine) reserveDriveResume(ctx context.Context, g *writeGrant, o DriveWriteOffer, version string) (*driveResume, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g.resumeInfo == nil || !filepath.IsAbs(g.ResumeDir) || !validDigest(version) || o.Size < 0 || o.Size > 1<<40 || !writePath(o.Name) || g.PeerID != o.PeerID || g.Pin != o.Pin || g.Share != o.Share {
		return nil, ErrFile
	}
	p := &driveResume{path: e.driveResumePath(g, o, version), dirInfo: g.resumeInfo}
	if err := p.checkDir(); err != nil {
		return nil, err
	}
	key := dirLockKey(g.ResumeDir)
	if _, busy := writingDirs.LoadOrStore(key, struct{}{}); busy {
		return nil, ErrBusy
	}
	if _, busy := writing.LoadOrStore(p.path, true); busy {
		writingDirs.Delete(key)
		return nil, ErrBusy
	}
	return p, nil
}

func (p *driveResume) release() {
	writing.Delete(p.path)
	writingDirs.Delete(dirLockKey(filepath.Dir(p.path)))
}

// Budget counts payloads, with a separate cap on the number of sidecars.
// Do not evict other interrupted uploads to admit a new one.
func (p *driveResume) checkQuota(ctx context.Context, left int64) error {
	if left < 0 {
		return ErrFile
	}
	dir := filepath.Dir(p.path)
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	own := filepath.Base(p.path)
	count := 0
	for {
		entries, err := f.ReadDir(64)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			payload := piecePayload(name)
			if !piecesName(payload) || name != payload && name != payload+".map" && name != payload+".map.tmp" {
				return ErrFile
			}
			st, err := entry.Info()
			if os.IsNotExist(err) { // concurrent clear of an idle file
				continue
			}
			if err != nil || !st.Mode().IsRegular() {
				return ErrFile
			}
			if payload != own {
				count++
				if count > 4093 {
					return ErrFile
				}
				if name == payload {
					left -= st.Size()
				}
				if left < 0 {
					return ErrFile
				}
			}
		}
	}
}

func (e *Engine) openDriveResume(ctx context.Context, g *writeGrant, o DriveWriteOffer, version string) (*driveResume, error) {
	p, err := e.reserveDriveResume(ctx, g, o, version)
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			if p.File != nil {
				p.File.Close()
			}
			p.release()
		}
	}()
	if err := p.checkQuota(ctx, g.Quota-o.Size); err != nil {
		return nil, err
	}
	if err := p.checkDir(); err != nil {
		return nil, err
	}
	name := filepath.Base(o.Name)
	n := (o.Size + chunkSize - 1) / chunkSize
	m := pieceMap{Partial: Partial{Key: pieceKey(p.path), Kind: "file", Name: name, Total: o.Size}, Bits: make([]byte, (n+7)/8)}
	before, err := os.Lstat(p.path)
	flags := os.O_RDWR
	switch {
	case os.IsNotExist(err):
		flags |= os.O_CREATE | os.O_EXCL
	case err != nil || !before.Mode().IsRegular():
		return nil, ErrFile
	}
	p.File, err = os.OpenFile(p.path, flags, 0600)
	if err != nil {
		return nil, err
	}
	st, err := p.File.Stat()
	if err != nil || !st.Mode().IsRegular() || before != nil && !os.SameFile(before, st) {
		return nil, ErrFile
	}
	prev, err := readMap(p.path)
	if err == nil && prev.Name == name && prev.Kind == "file" && prev.Total == o.Size && prev.BlockSize == 0 && len(prev.Bits) == len(m.Bits) {
		for i := 0; m.Done < o.Size && prev.has(i); i++ {
			end := min(m.Done+chunkSize, o.Size)
			if end > prev.Done || end > st.Size() {
				break
			}
			m.mark(i)
			m.Done = end
		}
	} else if err != nil && !os.IsNotExist(err) && !errors.Is(err, ErrFile) {
		return nil, err
	}
	if err := p.File.Truncate(m.Done); err != nil {
		return nil, err
	}
	p.pieces = m
	p.Offset = m.Done
	p.PrefixSHA = digest(nil)
	if m.Done > 0 {
		p.PrefixSHA, err = e.fileHash(ctx, io.NewSectionReader(p.File, 0, m.Done))
		if err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.checkDir(); err != nil {
		return nil, err
	}
	if err := m.save(p.path); err != nil {
		return nil, err
	}
	ready = true
	return p, nil
}

func (p *driveResume) Write(b []byte) (int, error) {
	if p.File == nil {
		return 0, os.ErrClosed
	}
	if int64(len(b)) > p.pieces.Total-p.Offset {
		return 0, ErrFile
	}
	n, err := p.File.WriteAt(b, p.Offset)
	p.Offset += int64(n)
	if err != nil {
		return n, err
	}
	// The journal can only advance to a contiguous complete block (or the
	// short final block). A crash can lose a hint, never bypass validation.
	done := p.Offset - p.Offset%chunkSize
	if p.Offset == p.pieces.Total {
		done = p.Offset
	}
	if done > p.pieces.Done {
		if err := p.checkDir(); err != nil {
			return n, err
		}
		m := p.pieces
		for off := m.Done; off < done; off += chunkSize {
			m.mark(int(off / chunkSize))
		}
		m.Done = done
		if err := m.save(p.path); err != nil {
			return n, err
		}
		p.pieces = m
	}
	return n, nil
}

func (p *driveResume) remove() error {
	if err := p.checkDir(); err != nil {
		return err
	}
	// A Drive partial is always a single regular file. Do not recurse into
	// an unexpected directory, even when its name is a valid piece key.
	for _, suffix := range []string{"", ".map", ".map.tmp"} {
		name := p.path + suffix
		st, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !st.Mode().IsRegular() {
			return ErrFile
		}
		if err := os.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

func (p *driveResume) Close(discard bool) error {
	if p.File == nil {
		return nil
	}
	defer p.release()
	discard = discard || p.pieces.Done == 0
	var err error
	if !discard && p.Offset != p.pieces.Done {
		err = p.File.Truncate(p.pieces.Done)
	}
	err = errors.Join(err, p.File.Close())
	p.File = nil
	if discard {
		err = errors.Join(err, p.remove())
	}
	return err
}

func (e *Engine) discardDriveResume(ctx context.Context, g *writeGrant, o DriveWriteOffer, version string) error {
	p, err := e.reserveDriveResume(ctx, g, o, version)
	if err != nil {
		return err
	}
	defer p.release()
	return p.remove()
}
