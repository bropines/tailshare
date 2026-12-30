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
	e := r.e
	if e == nil || e.ctx.Err() != nil || e.cfg.ReceiveDir == "" {
		return "", ErrClosed
	}
	if r.total > e.cfg.MaxFileSize {
		return "", ErrFile
	}
	if !r.canRead() {
		return "", ErrRejected
	}
	id, err := newID()
	if err != nil {
		return "", err
	}
	part := filepath.Join(e.cfg.ReceiveDir, id+".part")
	if _, loaded := writing.LoadOrStore(part, true); loaded {
		return "", ErrBusy
	}
	defer writing.Delete(part)
	if !e.reserve(part, r.total) {
		return "", ErrBusy
	}
	defer e.release(part)
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(part)
	_, err = r.Fetch(ctx, f, nil)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if e.cfg.MarkFile != nil && e.cfg.MarkFile(part) != nil {
		return "", ErrFile
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if !r.canRead() {
		return "", ErrRejected
	}
	dst := filepath.Join(e.cfg.ReceiveDir, id+".bin")
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return "", ErrClosed
	}
	if err = os.Rename(part, dst); err != nil {
		return "", err
	}
	return dst, nil
}
