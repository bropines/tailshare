package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrDriveConflict    = errors.New("Drive version conflict")
	ErrDriveUnsupported = errors.New("peer does not advertise Drive writes")
	ErrDriveUncertain   = errors.New("Drive commit acknowledgement missing")
)

// DriveWriteOffer describes one authenticated attempt. Name is a portable
// relative path. Empty Previous means create only. Otherwise it is the
// SHA-256 of the required old contents, not a Drive index ID.
type DriveWriteOffer struct {
	PeerID, Pin, Share, Name, Previous string
	Size                               int64
	// Discard requests removal of an idle partial only, never the committed file.
	Discard bool
}

// DriveWriteGrant authorizes one peer for a dedicated private directory.
// The reserved .ts-write-<32 lowercase hex> files are crash recovery stages.
// The host must exclude external writers and mounts, protect the directory
// on Windows and never place credentials or executable search paths here.
// Approve is required for every write, must honor ctx and must not call Close.
type DriveWriteGrant struct {
	PeerID, Pin, Share, Dir string
	// ResumeDir enables Partial v2 in a separate private, single-process directory.
	ResumeDir string
	Quota     int64
	TTL       time.Duration
	Approve   func(context.Context, DriveWriteOffer) bool
}
type writeGrant struct {
	DriveWriteGrant
	ctx              context.Context
	cancel           context.CancelFunc
	info, resumeInfo os.FileInfo
}

var writingDirs sync.Map

func writePath(name string) bool {
	if len(name) > 1024 || !fs.ValidPath(name) || strings.Count(name, "/") > 31 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !safeName(part) || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}
func validShare(name string) bool { return safeName(name) && !strings.HasPrefix(name, ".") }

// GrantDriveWrites replaces the engine's previous write grant. It never
// grants read access. Configure a separate explicit drive-write ACL on both
// endpoints. Cancel ctx or call StopDriveWrites to revoke.
func (e *Engine) GrantDriveWrites(ctx context.Context, g DriveWriteGrant) error {
	if !validShare(g.Share) || !filepath.IsAbs(g.Dir) || g.Quota < 1 || g.Quota > 1<<50 || g.TTL <= 0 || g.TTL > 24*time.Hour || g.Approve == nil {
		return ErrFile
	}
	if g.PeerID == "" || !validDigest(g.Pin) || e.cfg.Pin(g.PeerID) != g.Pin {
		return ErrUntrusted
	}
	if e.cfg.Authorize == nil {
		return ErrRejected
	}
	if privateDir(g.Dir) != nil {
		return ErrFile
	}
	dir, err := filepath.EvalSymlinks(g.Dir)
	if err != nil {
		return ErrFile
	}
	g.Dir = dir
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || driveOverlaps(dir, e.cfg.ReceiveDir) || driveOverlaps(dir, e.cfg.ReceiptDir) {
		return ErrFile
	}
	var resumeInfo os.FileInfo
	if g.ResumeDir != "" {
		if !filepath.IsAbs(g.ResumeDir) || privateDir(g.ResumeDir) != nil {
			return ErrFile
		}
		g.ResumeDir, err = filepath.EvalSymlinks(g.ResumeDir)
		if err != nil || driveOverlaps(g.ResumeDir, dir) || driveOverlaps(g.ResumeDir, e.cfg.ReceiveDir) || driveOverlaps(g.ResumeDir, e.cfg.ReceiptDir) {
			return ErrFile
		}
		resumeInfo, err = os.Lstat(g.ResumeDir)
		if err != nil || !resumeInfo.IsDir() {
			return ErrFile
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil || ctx.Err() != nil {
		return ErrClosed
	}
	e.stopDriveWritesLocked()
	lifetime, cancel := context.WithTimeout(ctx, g.TTL)
	grant := &writeGrant{g, lifetime, cancel, info, resumeInfo}
	e.writeGrant = grant
	context.AfterFunc(lifetime, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.writeGrant == grant {
			e.writeGrant = nil
		}
	})
	return nil
}
func driveOverlaps(dir, other string) bool {
	if other == "" {
		return false
	}
	target, err := filepath.EvalSymlinks(other)
	if err != nil {
		return true
	}
	dir, target = dirLockKey(dir), dirLockKey(target)
	for _, pair := range [][2]string{{dir, target}, {target, dir}} {
		if rel, err := filepath.Rel(pair[0], pair[1]); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

func (e *Engine) stopDriveWritesLocked() {
	if e.writeGrant != nil {
		e.writeGrant.cancel()
		e.writeGrant = nil
	}
}

// StopDriveWrites prevents any further commits under the current grant.
// It does not revoke a separate read publication.
func (e *Engine) StopDriveWrites() { e.mu.Lock(); defer e.mu.Unlock(); e.stopDriveWritesLocked() }

func (e *Engine) writeAllowed(ctx context.Context, o DriveWriteOffer, out bool) bool {
	return e.cfg.Authorize != nil && e.allowed(AccessRequest{PeerID: o.PeerID, Pin: o.Pin, Kind: "drive-write", Name: o.Share, Size: o.Size, Outgoing: out}) && e.targetPin(ctx, o.PeerID) == o.Pin && ctx.Err() == nil && e.ctx.Err() == nil
}

func (e *Engine) driveHash(ctx context.Context, f *os.File, info os.FileInfo) (string, error) {
	h := sha256.New()
	if err := e.hashReader(ctx, io.NewSectionReader(f, 0, info.Size()), h); err != nil {
		return "", err
	}
	end, err := f.Stat()
	if err != nil || !os.SameFile(info, end) || end.Size() != info.Size() || !end.ModTime().Equal(info.ModTime()) {
		return "", ErrDriveConflict
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Refuse symlinks, special files and unbounded scans even if the share
// directory was incorrectly populated. Quota applies to committed bytes.
func checkWriteQuota(ctx context.Context, root *os.Root, o DriveWriteOffer, quota int64, stage string) error {
	left := quota - o.Size
	count := 0
	if left < 0 {
		return ErrFile
	}
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return ErrFile
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if path == "." || path == stage {
			return nil
		}
		// Only prune SDK stages at the top level, under the exclusive
		// directory reservation. Never follow links or remove a directory.
		if suffix, ok := strings.CutPrefix(path, ".ts-write-"); stage == "" && ok && len(suffix) == 32 {
			if _, err := hex.DecodeString(suffix); err != nil || suffix != strings.ToLower(suffix) {
				return ErrFile
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return ErrFile
			}
			return root.Remove(path)
		}
		count++
		if count > 4096 || count == 4096 && o.Previous == "" || !writePath(path) {
			return ErrFile
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return ErrFile
		}
		if path != o.Name {
			left -= info.Size()
		}
		if left < 0 {
			return ErrFile
		}
		return nil
	})
}

func (e *Engine) writeVersion(ctx context.Context, root *os.Root, o DriveWriteOffer) (os.FileInfo, error) {
	name := filepath.FromSlash(o.Name)
	st, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) && o.Previous == "" {
		return nil, nil
	}
	if err != nil || o.Previous == "" || !st.Mode().IsRegular() || st.Size() > e.cfg.MaxFileSize {
		return nil, ErrDriveConflict
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, ErrDriveConflict
	}
	defer f.Close()
	sum, err := e.driveHash(ctx, f, st)
	if err != nil || sum != o.Previous {
		return nil, ErrDriveConflict
	}
	return st, nil
}

func (e *Engine) commitDriveWrite(g *writeGrant, root *os.Root, o DriveWriteOffer, stage string, info os.FileInfo) error {
	if err := checkWriteQuota(g.ctx, root, o, g.Quota, stage); err != nil {
		return err
	}
	original, err := e.writeVersion(g.ctx, root, o)
	if err != nil {
		return err
	}
	if !e.writeAllowed(g.ctx, o, false) {
		return ErrRejected
	}
	name := filepath.FromSlash(o.Name)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.writeGrant != g || g.ctx.Err() != nil || e.ctx.Err() != nil {
		return ErrRejected
	}
	current, err := root.Lstat(stage)
	if err != nil || !sameDriveFile(info, current) {
		return ErrFile
	}
	if original == nil {
		// Atomic create-if-absent. Never fall back to overwriting via Rename.
		if err = root.Link(stage, name); errors.Is(err, os.ErrExist) {
			return ErrDriveConflict
		}
		return err
	}
	old, err := root.Lstat(name)
	if err != nil || !sameDriveFile(original, old) {
		return ErrDriveConflict
	}
	return root.Rename(stage, name)
}
func sameDriveFile(a, b os.FileInfo) bool {
	return b.Mode().IsRegular() && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
