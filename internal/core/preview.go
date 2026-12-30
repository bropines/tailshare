package core

import (
	"context"
	"io"
	"sync"
)

// Preview is a seekable cursor over verified SmartReader extents. It supports
// independent cursors and concurrent ReadAt calls. Close cancels only this
// cursor. The owner must close the SmartReader after all cursors are closed.
type Preview struct {
	ctx    context.Context
	stop   context.CancelFunc
	reader *SmartReader
	mu     sync.Mutex
	pos    int64
}

func (c *SmartReader) Preview(ctx context.Context) *Preview {
	ctx, cancel := context.WithCancel(ctx)
	return &Preview{ctx: ctx, stop: cancel, reader: c}
}
func (p *Preview) Close() error { p.stop(); return nil }
func (p *Preview) ReadAt(buf []byte, off int64) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	return p.reader.ReadAtContext(p.ctx, buf, off)
}
func (p *Preview) Read(buf []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, err := p.ReadAt(buf, p.pos)
	p.pos += int64(n)
	return n, err
}
func (p *Preview) Seek(offset int64, whence int) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reader.status(p.ctx); err != nil {
		return p.pos, err
	}
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = p.pos
	case io.SeekEnd:
		base = p.reader.Size()
	default:
		return p.pos, ErrFile
	}
	if base+offset < 0 {
		return p.pos, ErrFile
	}
	p.pos = base + offset
	return p.pos, nil
}
