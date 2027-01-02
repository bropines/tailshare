// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"github.com/bropines/tailshare/internal/core"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	ts "github.com/bropines/tailshare"
)

func driveOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	for _, p := range [][2]string{{a, b}, {b, a}} {
		if rel, err := filepath.Rel(p[0], p[1]); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

// Only the trusted embedding host supplies a root. Resolve platform aliases
// (including /tmp on macOS) once. A symlink as the selected item is invalid.
func (d *driveState) checkedRoot(path string, privateDirectory bool) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return "", ts.ErrFile
	}
	st, err := os.Lstat(path)
	if err != nil || !(st.IsDir() || st.Mode().IsRegular()) || privateDirectory && (!st.IsDir() || !privateAt(path, st)) {
		return "", ts.ErrFile
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	actual, err := os.Lstat(path)
	if err != nil || !os.SameFile(st, actual) {
		return "", ts.ErrFile
	}
	dir := path
	if !actual.IsDir() {
		dir = filepath.Dir(path)
	}
	if !core.PublicTree(dir) {
		return "", ts.ErrFile
	}
	for _, root := range d.roots {
		info, err := os.Lstat(root)
		if err != nil || os.SameFile(st, info) || driveOverlap(path, root) {
			return "", ts.ErrFile
		}
	}
	return path, nil
}

// Stream directory entries in bounded batches. Reopen files by descriptor
// with identity and link count validation on every read, including indexing.
func (s *instance) driveItems(ctx context.Context, path string) ([]ts.Item, error) {
	var items []ts.Item
	// Root the index walk to prevent swapped parents from redirecting reads.
	tree, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	var visit func(string, string, int) error
	visit = func(path, name string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 32 || len(items) >= 4096 || len(name) > 1024 {
			return ts.ErrFile
		}
		rel := filepath.FromSlash(name)
		st, err := tree.Lstat(rel)
		if err != nil {
			return err
		}
		if st.Mode().IsRegular() {
			items = append(items, ts.Item{Name: name, Open: func() (*os.File, error) {
				f, err := s.safeSource(path)
				if err != nil {
					return nil, err
				}
				curr, err := f.Stat()
				if err != nil || !os.SameFile(st, curr) {
					f.Close()
					return nil, ts.ErrFile
				}
				return f, nil
			}})
			return nil
		}
		if !st.IsDir() || os.SameFile(st, s.profile) {
			return ts.ErrFile
		}
		items = append(items, ts.Item{Name: name, Dir: true})
		f, err := tree.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		now, err := f.Stat()
		if err != nil || !os.SameFile(st, now) {
			return ts.ErrFile
		}
		for {
			names, err := f.Readdirnames(64)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			for _, child := range names {
				if strings.ContainsAny(child, "/\\") {
					return ts.ErrFile
				}
				if err := visit(filepath.Join(path, child), name+"/"+child, depth+1); err != nil {
					return err
				}
			}
		}
	}
	err = visit(path, filepath.Base(path), 1)
	return items, err
}
