package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bropines/tailshare"
	"golang.org/x/text/unicode/norm"
)

type syncFile struct {
	SHA   string
	Bytes int64
}
type syncTree map[string]syncFile

type syncManifest struct {
	Share, Base string
	Limit       int64
	Delete      bool
	Files       syncTree
}

func (t syncTree) digest() string {
	data, _ := json.Marshal(t)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func syncHash(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil && strings.ToLower(s) == s
}

const syncTemp = ".tailshare-sync-"

// Check every prefix, including implicit parent directories, before writing.
func (t syncTree) validate() error {
	if t == nil || len(t) > 4096 {
		return tailshare.ErrFile
	}
	seen := map[string]string{}
	for name, f := range t {
		if !syncHash(f.SHA) || f.Bytes < 0 || f.Bytes > 1<<40 || len(name) > 1024 || strings.Count(name, "/") >= 31 {
			return tailshare.ErrFile
		}
		parts := strings.Split(name, "/")
		for i, p := range parts {
			if !portablePart(p) || strings.HasPrefix(strings.ToLower(p), syncTemp) {
				return tailshare.ErrFile
			}
			prefix := strings.Join(parts[:i+1], "/")
			key := strings.ToUpper(norm.NFC.String(prefix))
			if before := seen[key]; before != "" && before != prefix || prefix != name && t[prefix].SHA != "" {
				return errors.New("conflicting sync paths")
			}
			seen[key] = prefix
			if len(seen) >= 4096 {
				return tailshare.ErrFile
			}
		}
	}
	return nil
}

func syncContent(ctx context.Context, r io.Reader, size int64, dst io.Writer) (syncFile, error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(contextReader{ctx, r}, size+1))
	if err != nil {
		return syncFile{}, err
	}
	if n != size {
		return syncFile{}, tailshare.ErrFile
	}
	return syncFile{fmt.Sprintf("%x", h.Sum(nil)), n}, nil
}

// Reuse the bounded folder walk, protected profile check and checked file openers.
func scanSync(ctx context.Context, j job, dir string) (syncTree, error) {
	t := syncTree{}
	err := syncPushProtected(ctx, j, "", filepath.Dir(dir), true, false, io.Discard, func(items []tailshare.Item) error {
		for _, item := range items {
			if item.Dir {
				if strings.HasPrefix(strings.ToLower(filepath.Base(item.Name)), syncTemp) {
					return tailshare.ErrFile
				}
				continue
			}
			f, err := item.Open()
			if err != nil {
				return err
			}
			st, err := f.Stat()
			if err != nil {
				f.Close()
				return err
			}
			name := strings.TrimPrefix(item.Name, j.source.Name()+"/")
			t[name], err = syncContent(ctx, f, st.Size(), io.Discard)
			f.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return t, t.validate()
}

type syncPlan struct {
	Result    syncTree
	Conflicts []string
}

// The common checkpoint must match on both machines. A lost checkpoint or
// interrupted run falls back to a union, never to inferred deletions.
func mergeSync(a, b syncManifest, base syncTree) (syncPlan, error) {
	if a.Share != b.Share || a.Share == "" || a.Files.validate() != nil || b.Files.validate() != nil {
		return syncPlan{}, tailshare.ErrProtocol
	}
	if a.Base != b.Base || a.Base != base.digest() {
		base = nil
	}
	union := maps.Clone(a.Files)
	maps.Copy(union, b.Files)
	if err := union.validate(); err != nil {
		return syncPlan{}, err
	}
	p := syncPlan{Result: maps.Clone(union)}
	copies := syncTree{}
	for _, name := range slices.Sorted(maps.Keys(union)) {
		x, y, old := a.Files[name], b.Files[name], base[name]
		switch {
		case x == y:
		case x.SHA == "" || y.SHA == "":
			if a.Delete && b.Delete && old == union[name] {
				delete(p.Result, name)
			}
		case x == old:
			p.Result[name] = y
		case y == old:
			p.Result[name] = x
		default:
			// Deterministic across roles and independent of clock skew.
			if x.SHA > y.SHA {
				x, y = y, x
			}
			copyName := name + ".conflict-" + y.SHA[:12]
			if _, exists := union[copyName]; exists && union[copyName] != y {
				return syncPlan{}, errors.New("conflict copy already exists with different content")
			}
			p.Result[name], copies[copyName] = x, y
			p.Conflicts = append(p.Conflicts, name)
		}
	}
	// A previous conflict copy can also be a deletion candidate this round.
	// Keep the newly required copy even if that deletion sorted after its source.
	maps.Copy(p.Result, copies)
	return p, p.Result.validate()
}

// Bound expanded changes even when one incoming blob has many destinations.
func syncFits(old, next syncTree, limit int64) bool {
	if limit < 0 || limit > 1<<40 {
		return false
	}
	for name, want := range next {
		if old[name] != want {
			if want.Bytes > limit {
				return false
			}
			limit -= want.Bytes
		}
	}
	return true
}

// Transfer one blob per distinct missing hash, including conflict versions.
func syncMissing(dst, src, result syncTree) (map[string]string, int64, error) {
	have := map[string]bool{}
	for _, f := range dst {
		have[f.SHA] = true
	}
	names := map[string]string{}
	for name, f := range src {
		names[f.SHA] = name
	}
	need := map[string]string{}
	var total int64
	for _, f := range result {
		if have[f.SHA] || need[f.SHA] != "" {
			continue
		}
		if names[f.SHA] == "" || total > 1<<40-f.Bytes {
			return nil, 0, tailshare.ErrFile
		}
		need[f.SHA] = names[f.SHA]
		total += f.Bytes
	}
	return need, total, nil
}
