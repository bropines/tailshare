package core

import (
	"context"
	"os"
)

// verifyTarget rereads the entire file after the final PUT. In particular,
// later writes can mask changes to a previously hashed prefix, so we never
// substitute pre-finish hashes or timestamps for the final SHA-256.
// File.Sync is independent of the read offset and can overlap this pass.
func (e *Engine) verifyTarget(ctx context.Context, t target, single bool) bool {
	f, err := os.OpenFile(t.path, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() != t.total {
		f.Close()
		return false
	}
	var synced chan error
	if single && e.cfg.ParallelSync && !e.cfg.LowPower && t.total >= 4*chunkSize && e.cfg.Resources.streamLimit() > 2 {
		synced = make(chan error, 1)
		go func() { synced <- f.Sync() }()
	}
	sum, hashErr := e.fileHash(ctx, f)
	var syncErr error
	if synced != nil {
		syncErr = <-synced
	} else {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	if hashErr != nil || sum != t.hash || syncErr != nil || closeErr != nil {
		return false
	}
	after, err := os.Lstat(t.path)
	if err != nil || !os.SameFile(before, after) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return false
	}
	return e.cfg.MarkFile == nil || e.cfg.MarkFile(t.path) == nil
}
