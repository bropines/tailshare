package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"runtime"
	"sync"
)

// The scheduler reads each block in file order. Workers can finish in any
// order and retry the same immutable bytes without advancing the digest.
type fileDigest struct {
	source source
	whole  hash.Hash
}

func (e *Engine) startDigest(ctx context.Context, src source, offset int64) (*fileDigest, error) {
	d := &fileDigest{source: src, whole: sha256.New()}
	if offset > 0 {
		prefix := &io.LimitedReader{R: src.file, N: offset}
		if err := e.hashReader(ctx, prefix, d.whole); err != nil {
			return nil, err
		}
		if prefix.N != 0 {
			return nil, ErrFile
		}
	}
	return d, nil
}

var blockBuffers = sync.Pool{New: func() any { return new([chunkSize]byte) }}

func (d *fileDigest) read(ctx context.Context, e *Engine, b block) (source, func(), error) {
	src := d.source
	if !src.unchanged(src.file) {
		return source{}, nil, ErrFile
	}
	// Bound live payloads across all jobs, even when many peers are slow.
	limit := min(StreamLimit, e.cfg.MaxStreams+2)
	if e.cfg.LowPower {
		limit = min(limit, 2)
	}
	if runtime.GOOS == "android" || runtime.GOOS == "ios" {
		limit = min(limit, 4)
	}
	release, err := e.fastBuffers.acquire(ctx, limit, src.info.Size() <= smallFile)
	if err != nil {
		return source{}, nil, err
	}
	var buf *[chunkSize]byte
	if b.n == chunkSize {
		buf = blockBuffers.Get().(*[chunkSize]byte)
		src.buffer = buf[:]
	} else {
		src.buffer = make([]byte, b.n)
	}
	free := func() {
		clear(src.buffer)
		if buf != nil {
			blockBuffers.Put(buf)
		}
		release()
	}
	if _, err = io.ReadFull(src.file, src.buffer); err != nil || !src.unchanged(src.file) {
		free()
		return source{}, nil, ErrFile
	}
	d.whole.Write(src.buffer)
	if b.n == src.info.Size() {
		src.inlineHash = d.sum()
	} else {
		src.inlineHash = digest(src.buffer)
	}
	return src, free, nil
}
func (d *fileDigest) sum() string { return hex.EncodeToString(d.whole.Sum(nil)) }
