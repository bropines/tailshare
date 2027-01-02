package daemon

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/internal/core"
)

// Read through a rooted handle, reject changes during the scan and stop
// even a growing file at its reserved length. Reuse a single bounded buffer.
func scanFile(ctx context.Context, root *os.Root, rel string, expected os.FileInfo, buf []byte, to io.Writer, prefix *syncPrefix) (string, error) {
	before, err := root.Lstat(rel)
	if err != nil || !before.Mode().IsRegular() || !os.SameFile(before, expected) {
		return "", ts.ErrFile
	}
	f, err := root.OpenFile(rel, syncReadFlags, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	matches := func() bool {
		st, err := f.Stat()
		return err == nil && core.SingleLink(f) && os.SameFile(st, expected) && st.Size() == expected.Size() && st.ModTime() == expected.ModTime()
	}
	if !matches() {
		return "", ts.ErrFile
	}
	h := sha256.New()
	left := expected.Size()
	if prefix != nil && prefix.offset > 0 {
		if prefix.offset > left {
			return "", ts.ErrFile
		}
		if err := scanBytes(ctx, f, h, prefix.offset, buf); err != nil {
			return "", err
		}
		if prefix.keep(h) {
			left -= prefix.offset
		} else {
			// A stale prefix must never cause us to omit source bytes.
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return "", err
			}
			h.Reset()
		}
	}
	var w io.Writer = h
	if to != nil {
		w = io.MultiWriter(h, to)
	}
	if err := scanBytes(ctx, f, w, left, buf); err != nil {
		return "", err
	}
	after, err := root.Lstat(rel)
	if err != nil || !os.SameFile(after, expected) || !matches() {
		return "", ts.ErrFile
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func scanBytes(ctx context.Context, f io.Reader, w io.Writer, left int64, buf []byte) error {
	for left > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		block := buf[:min(int64(len(buf)), left)]
		if _, err := io.ReadFull(f, block); err != nil {
			return err
		}
		if _, err := w.Write(block); err != nil {
			return err
		}
		left -= int64(len(block))
	}
	return nil
}

// pushSync emits one consent-gated batch containing only changed regular
// files. Staging prevents a concurrent edit from changing a queued payload.
func (s *Service) pushSync(ctx context.Context, t *syncTask, previous map[string]string) (map[string]string, error) {
	p := t.plan
	root, err := os.OpenRoot(p.Directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st, err := root.Stat(".")
	if err != nil || !os.SameFile(st, t.root) {
		return nil, ts.ErrFile
	}
	var items []ts.Item
	var staged []os.FileInfo
	defer func() {
		for _, item := range items {
			os.Remove(item.Path)
		}
	}()
	buf := make([]byte, 64<<10)
	next := map[string]string{}
	remaining, count := p.MaxBytes, 1
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		f, err := root.OpenFile(dir, syncReadFlags, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		for {
			if err = ctx.Err(); err != nil {
				return err
			}
			entries, err := f.ReadDir(64)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			for _, entry := range entries {
				count++
				rel := filepath.Join(dir, entry.Name())
				name := filepath.ToSlash(rel)
				// Fail closed if a writable Drive root was included by mistake.
				if reservedSyncName(entry.Name()) || count > 4096 || depth > 32 || len(name) > 1024 || strings.Contains(name, "\\") || !filepath.IsLocal(rel) {
					return ts.ErrFile
				}
				info, err := root.Lstat(rel)
				if err != nil {
					return err
				}
				if info.IsDir() {
					if err = walk(rel, depth+1); err != nil {
						return err
					}
					continue
				}
				if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > remaining {
					return ts.ErrFile
				}
				remaining -= info.Size()
				key := syncDigest(name)
				sum, err := scanFile(ctx, root, rel, info, buf, nil, nil)
				if err != nil {
					return err
				}
				next[key] = sum
				if previous[key] == sum {
					continue
				}
				tmp, err := os.CreateTemp(s.cfg.OutboxDir, ".sync-payload-")
				if err != nil {
					return err
				}
				staged = append(staged, info)
				items = append(items, ts.Item{Name: name, Path: tmp.Name()})
				digest, err := scanFile(ctx, root, rel, info, buf, tmp, nil)
				closeErr := tmp.Close()
				if err != nil {
					return err
				}
				if closeErr != nil {
					return closeErr
				}
				if digest != sum {
					return ts.ErrFile
				}
			}
		}
	}
	if err = walk(".", 1); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		if err = s.syncAllowed(ctx, p); err != nil {
			return nil, err
		}
		// Fail closed if the approved source or a staged name was
		// replaced while hashing another file or checking consent.
		st, err := os.Lstat(p.Directory)
		if err != nil || !os.SameFile(st, t.root) {
			return nil, ts.ErrFile
		}
		for i, item := range items {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			now, err := root.Lstat(filepath.FromSlash(item.Name))
			was := staged[i]
			if err != nil || !os.SameFile(now, was) || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime()) {
				return nil, ts.ErrFile
			}
		}
		if err = s.engine.SendBatch(ctx, p.Peer, items); err != nil {
			return nil, err
		}
	}
	return next, nil
}
