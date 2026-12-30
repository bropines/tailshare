package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"runtime"
	"sync"
	"time"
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

// Exact size classes avoid retaining a 4 MiB allocation per small lane.
var blockBuffers [5]sync.Pool

func pooledBlock(n int64) (*[]byte, *sync.Pool) {
	for i := range blockBuffers {
		if n == chunkSize>>i {
			p := &blockBuffers[i]
			if b, ok := p.Get().(*[]byte); ok {
				return b, p
			}
			b := make([]byte, n)
			return &b, p
		}
	}
	b := make([]byte, n)
	return &b, nil
}

func (d *fileDigest) readMeasured(ctx context.Context, e *Engine, b block, t *blockTiming) (source, func(), error) {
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
	start := time.Now()
	small := src.info.Size() <= smallFile
	release, err := e.fastBuffers.acquire(ctx, limit, small)
	if err != nil {
		return source{}, nil, err
	}
	var pool *sync.Pool
	var buf *[]byte
	r := e.cfg.Resources
	if r != nil {
		src.buffer, err = r.buffer(ctx, e.ctx, b.n, small)
		if err != nil {
			release()
			return source{}, nil, err
		}

	} else {
		buf, pool = pooledBlock(b.n)
		src.buffer = *buf
	}
	free := func() {
		if r != nil {
			r.put(src.buffer)
		} else {
			clear(src.buffer)
		}
		if pool != nil {
			pool.Put(buf)
		}
		release()
	}
	t.queue += time.Since(start)
	start = time.Now()
	_, err = io.ReadFull(src.file, src.buffer)
	t.read += time.Since(start)
	if err != nil || !src.unchanged(src.file) {
		free()
		return source{}, nil, ErrFile
	}
	if r != nil {
		start = time.Now()
		if err := r.hash(ctx, e.ctx); err != nil {
			free()
			return source{}, nil, err
		}
		defer r.releaseHash()
		t.queue += time.Since(start)
	}
	start = time.Now()
	d.whole.Write(src.buffer)
	if b.n == src.info.Size() {
		src.inlineHash = d.sum()
	}
	t.hash += time.Since(start)
	return src, free, nil
}
func (d *fileDigest) sum() string { return hex.EncodeToString(d.whole.Sum(nil)) }
