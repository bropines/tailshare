package main

import (
	"context"
	"encoding/hex"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/bropines/tailshare"
	"golang.org/x/text/unicode/norm"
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

func validHydration(total, start, length int64) bool {
	return start >= 0 && start%4096 == 0 && length > 0 && start < total && length <= total-start && (length%4096 == 0 || start+length == total)
}

func (h *hydration) read(ctx context.Context, start, length int64, emit func(int64, []byte) error) error {
	total := h.source.Size()
	if !validHydration(total, start, length) {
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

var projectDrive func(context.Context, *tailshare.SmartReader, string, time.Duration, io.Writer) error

var projectCatalog func(context.Context, *tailshare.Engine, string, string, settings, []tailshare.DriveEntry, time.Duration, io.Writer) error

type projection struct {
	dirs  []string
	files []tailshare.DriveEntry
	sizes map[[32]byte]int64
}

// Preflight the complete namespace before touching disk. An implicit parent
// may also appear explicitly later in a catalog. File IDs can be shared.
func planProjection(rows []tailshare.DriveEntry) (*projection, error) {
	if len(rows) == 0 || len(rows) > 4096 {
		return nil, tailshare.ErrFile
	}
	p := &projection{sizes: make(map[[32]byte]int64)}
	type node struct {
		name          string
		dir, explicit bool
	}
	tree := map[string]node{}
	for _, r := range rows {
		if len(r.Name) > 1024 || strings.Count(r.Name, "/") >= 32 {
			return nil, tailshare.ErrFile
		}
		parts := strings.Split(r.Name, "/")
		for i, s := range parts {
			if !portablePart(s) {
				return nil, tailshare.ErrFile
			}
			name := strings.Join(parts[:i+1], "/")
			key := strings.ToUpper(norm.NFC.String(name))
			explicit := i == len(parts)-1
			dir := !explicit || r.Dir
			prev, exists := tree[key]
			if exists && (prev.name != name || dir != prev.dir || explicit && prev.explicit) {
				return nil, tailshare.ErrFile
			}
			tree[key] = node{name, dir, explicit || prev.explicit}
			if len(tree) > 4096 {
				return nil, tailshare.ErrFile
			}
			if dir && !exists {
				p.dirs = append(p.dirs, name)
			}
		}
		if r.Dir {
			if r.ID != "" || r.Size != 0 {
				return nil, tailshare.ErrFile
			}
			continue
		}
		var id [32]byte
		if len(r.ID) != 64 || strings.ToLower(r.ID) != r.ID || r.Size < 0 {
			return nil, tailshare.ErrFile
		}
		if _, err := hex.Decode(id[:], []byte(r.ID)); err != nil {
			return nil, tailshare.ErrFile
		}
		if size, ok := p.sizes[id]; ok && size != r.Size {
			return nil, tailshare.ErrFile
		}
		p.sizes[id] = r.Size
		p.files = append(p.files, r)
	}
	return p, nil
}

type projectionReader interface {
	rangeSource
	io.Closer
}

type catalogHydration struct {
	plan *projection
	open func(context.Context, string) (projectionReader, error)
	gate chan struct{}
}

func (c *catalogHydration) read(ctx context.Context, id [32]byte, size, start, length int64, emit func(int64, []byte) error) error {
	if n, ok := c.plan.sizes[id]; !ok || n != size || !validHydration(size, start, length) {
		return tailshare.ErrFile
	}
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := c.open(ctx, hex.EncodeToString(id[:]))
	if err != nil {
		return err
	}
	defer r.Close()
	if r.Size() != size {
		return tailshare.ErrFile
	}
	h := hydration{source: r, gate: make(chan struct{}, 1)}
	return h.read(ctx, start, length, emit)
}
