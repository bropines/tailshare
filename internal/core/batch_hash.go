package core

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// A progress sample is aggregate local I/O, never bytes delivered. Suppress
// the last sample until every worker rechecks its file and exits successfully.
type batchPreparation struct {
	e             *Engine
	mu            sync.Mutex
	event         Event
	started, last time.Time
}

func (p *batchPreparation) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.event.Done += int64(len(data))
	if p.event.Done < p.event.Total && time.Since(p.last) >= 200*time.Millisecond {
		p.emit()
	}
	return len(data), nil
}

func (p *batchPreparation) emit() {
	p.last = time.Now()
	if p.e.cfg.Diagnostics {
		p.event.Diagnostics = &TransferDiagnostics{Prepare: p.last.Sub(p.started)}
	}
	p.e.mu.Lock()
	defer p.e.mu.Unlock()
	if p.e.ctx.Err() == nil {
		p.e.cfg.Event(p.event)
	}
}

func (e *Engine) hashBatchFile(ctx context.Context, s *source, en *entry, progress *batchPreparation) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e.ctx.Err() != nil {
		return ErrClosed
	}
	if b := e.cfg.Resources; b != nil && b.managed {
		release, err := b.admitFile(ctx, e.ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	f, closeFile, err := s.open()
	if err != nil {
		return err
	}
	defer closeFile()
	if !s.unchanged(f) {
		return ErrFile
	}
	part := io.NewSectionReader(f, 0, en.Total)
	var r io.Reader = part
	if progress != nil {
		r = io.TeeReader(r, progress)
	}
	sum, err := e.fileHash(ctx, r)
	if err != nil {
		return err
	}
	if off, err := part.Seek(0, io.SeekCurrent); err != nil || off != en.Total || !s.unchanged(f) {
		return ErrFile
	}
	en.SHA256 = sum
	if en.Total <= chunkSize {
		s.batchHash = sum
	}
	return nil
}

func (e *Engine) hashBatch(ctx context.Context, peer, id string, sources []source, list []entry) error {
	workers := e.cfg.BatchHashWorkers
	if workers == 0 {
		for i, s := range sources {
			if !s.item.Dir {
				if err := e.hashBatchFile(ctx, &sources[i], &list[i], nil); err != nil {
					return err
				}
			}
		}
		return nil
	}
	var total int64
	count := 0
	for _, en := range list {
		if en.Dir {
			continue
		}
		if en.Total < 0 || en.Total > 1<<40-total {
			return ErrFile
		}
		total += en.Total
		count++
	}
	if count == 0 {
		return nil
	}
	workers = min(workers, count, e.cfg.MaxStreams)
	if e.cfg.LowPower {
		workers = 1
	}
	if b := e.cfg.Resources; b != nil {
		workers = min(workers, b.Stats().HashLimit)
	}
	tag, _ := ctx.Value(tagKey{}).(string)
	p := &batchPreparation{e: e, started: time.Now(), event: Event{ID: id, PeerID: peer, Kind: "batch", Type: "hashing", Outgoing: true, Tag: tag, Count: count, Total: total}}
	p.emit()
	// Entries are sorted in ascending size for transfer. Visit the largest
	// first while preparing to avoid ending with one slow worker.
	var next atomic.Int32
	next.Store(int32(len(sources)))
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for work.Err() == nil {
				i := next.Add(-1)
				if i < 0 || sources[i].item.Dir {
					return
				}
				if err := e.hashBatchFile(work, &sources[i], &list[i], p); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := context.Cause(work); err != nil {
		return err
	}
	if p.event.Done != total {
		return ErrFile
	}
	if total > 0 {
		p.emit()
	}
	return nil
}
