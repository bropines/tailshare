package main

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/bropines/tailshare"
)

// The OS callback can ask for very large ranges. Bound allocations and split
// replies on 4 KiB boundaries. Only EOF may end partway through a page.
type rangeSource interface {
	Size() int64
	ReadAtContext(context.Context, []byte, int64) (int, error)
}
type hydration struct {
	source rangeSource
	gate   chan struct{}
	mu     sync.Mutex
	start  int64
	last   []byte
}

func (h *hydration) read(ctx context.Context, start, length int64, emit func(int64, []byte) error) error {
	total := h.source.Size()
	if start < 0 || start%4096 != 0 || length <= 0 || start >= total || length > total-start || length%4096 != 0 && start+length != total {
		return tailshare.ErrFile
	}
	select {
	case h.gate <- struct{}{}:
		defer func() { <-h.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	for length > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		const page = 1 << 20
		base := start / page * page
		h.mu.Lock()
		data := h.last
		if h.start != base {
			data = nil
		}
		h.mu.Unlock()
		if data == nil {
			data = make([]byte, min(page, total-base))
			if n, err := h.source.ReadAtContext(ctx, data, base); err != nil {
				return err
			} else if n != len(data) {
				return io.ErrUnexpectedEOF
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			h.mu.Lock()
			h.last, h.start = data, base
			h.mu.Unlock()
		}
		off := start - base
		n := min(int64(len(data))-off, length)
		if err := emit(start, data[off:off+n]); err != nil {
			return err
		}
		start += n
		length -= n
	}
	return nil
}

var projectDrive func(context.Context, *tailshare.RemoteDrive, string, time.Duration, io.Writer) error
