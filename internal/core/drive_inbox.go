package core

import (
	"context"
	"os"
	"path/filepath"
)

// SaveToInbox downloads a verified snapshot into the engine's private inbox.
// It shares quota reservations with incoming transfers. The caller initiates
// the download explicitly and owns the returned path. No offer or event is
// generated. Failed downloads leave no resumable copy.
func (r *RemoteDrive) SaveToInbox(ctx context.Context) (string, error) {
	p, _, err := r.saveToInbox(ctx, nil)
	return p, err
}

// RepairToInbox constructs a new verified snapshot from matching local extents
// and remote data. The original handle remains read-only and caller owned.
// Reused includes identical extents fetched once in the same window.
func (r *RemoteDrive) RepairToInbox(ctx context.Context, basis *os.File) (path string, reused int64, err error) {
	if basis == nil {
		return "", 0, ErrFile
	}
	return r.saveToInbox(ctx, basis)
}
func (r *RemoteDrive) saveToInbox(ctx context.Context, basis *os.File) (string, int64, error) {
	e := r.e
	if e == nil || e.ctx.Err() != nil || e.cfg.ReceiveDir == "" {
		return "", 0, ErrClosed
	}
	if r.total > e.cfg.MaxFileSize {
		return "", 0, ErrFile
	}
	if !r.canRead() {
		return "", 0, ErrRejected
	}
	id, err := newID()
	if err != nil {
		return "", 0, err
	}
	// Use the existing non-resumable staging format. prepareStorage
	// removes orphaned directories after a crash and skips live writers.
	stage := filepath.Join(e.cfg.ReceiveDir, "."+id+".batch")
	if _, loaded := writing.LoadOrStore(stage, true); loaded {
		return "", 0, ErrBusy
	}
	defer writing.Delete(stage)
	if !e.reserve(stage, r.total) {
		return "", 0, ErrBusy
	}
	defer e.release(stage)
	if err = os.Mkdir(stage, 0700); err != nil {
		return "", 0, err
	}
	defer os.Remove(stage)
	part := filepath.Join(stage, "snapshot")
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(part)
	reused, err := r.Fetch(ctx, f, basis)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", 0, err
	}
	if e.cfg.MarkFile != nil && e.cfg.MarkFile(part) != nil {
		return "", 0, ErrFile
	}
	if err = ctx.Err(); err != nil {
		return "", 0, err
	}
	if !r.canRead() {
		return "", 0, ErrRejected
	}
	dst := filepath.Join(e.cfg.ReceiveDir, id+".bin")
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return "", 0, ErrClosed
	}
	if err = os.Rename(part, dst); err != nil {
		return "", 0, err
	}
	return dst, reused, nil
}
