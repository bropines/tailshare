package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bropines/tailshare"
)

type syncVersion struct {
	ID, Name, Kind string
	Created        time.Time
	File           syncFile
}

func syncRead(path string, value any) error {
	f, _, err := openChecked(path, nil)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 12<<20+1))
	if err != nil {
		return err
	}
	if len(b) > 12<<20 {
		return tailshare.ErrFile
	}
	return json.Unmarshal(b, value)
}

func syncHistory(dir, version string, out io.Writer) (syncVersion, error) {
	var v syncVersion
	entries, err := os.ReadDir(dir)
	if err != nil {
		return v, err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".version")
		if !ok || version != "" && version != id {
			continue
		}
		if err := syncRead(filepath.Join(dir, entry.Name()), &v); err != nil {
			return v, err
		}
		if id != v.ID || !syncHash(id) || (syncTree{v.Name: v.File}).validate() != nil {
			return v, tailshare.ErrFile
		}
		if version != "" {
			return v, nil
		}
		if err := json.NewEncoder(out).Encode(v); err != nil {
			return v, err
		}
	}
	if version != "" {
		return v, os.ErrNotExist
	}
	return v, nil
}

func syncID() string { var id [32]byte; rand.Read(id[:]); return fmt.Sprintf("%x", id) }

func syncSave(ctx context.Context, src, dst *os.File, want syncFile) error {
	got, err := syncContent(ctx, src, want.Bytes, dst)
	if err == nil && got != want {
		err = errors.New("sync file changed or corrupt")
	}
	if err == nil {
		err = dst.Sync()
	}
	if e := dst.Close(); err == nil {
		err = e
	}
	return err
}

func archiveSync(ctx context.Context, dir, name, kind string, src *os.File, want syncFile) error {
	v := syncVersion{syncID(), name, kind, time.Now().UTC(), want}
	blob := filepath.Join(dir, v.ID+".blob")
	dst, err := os.OpenFile(blob, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = syncSave(ctx, src, dst, want)
	if err == nil {
		err = writeSyncIndex(filepath.Join(dir, v.ID+".version"), v)
	}
	if err != nil {
		os.Remove(blob)
	}
	return err
}

func syncOpen(root *os.Root, name string) (*os.File, error) {
	rel := filepath.FromSlash(name)
	info, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	return checkedChild(root, rel, info)
}

// Refuse symlink parents even when the link points inside the chosen tree.
func syncParent(root *os.Root, name string) (*os.Root, error) {
	path := "."
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		path = filepath.Join(path, part)
		if err := root.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		st, err := root.Lstat(path)
		if err != nil || !st.IsDir() {
			return nil, tailshare.ErrFile
		}
	}
	return root.OpenRoot(path)
}

// Stage and verify all incoming data before touching existing files. Publish
// with exclusive links so a file created after planning cannot be overwritten.
func applySync(ctx context.Context, j job, dir string, old, next syncTree, blobs map[string]string, limit int64) error {
	if old.validate() != nil || next.validate() != nil {
		return tailshare.ErrFile
	}
	var aggregate int64
	for name, f := range next {
		if len(filepath.Base(j.value))+1+len(name) > 1024 || f.Bytes > 1<<40-aggregate {
			return tailshare.ErrFile
		}
		aggregate += f.Bytes
	}
	if !syncFits(old, next, limit) {
		return errors.New("sync changes exceed --max-bytes")
	}
	root, err := os.OpenRoot(j.value)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Stat("."); err != nil || !os.SameFile(st, j.source) {
		return tailshare.ErrFile
	}
	local := map[string]string{}
	for name, f := range old {
		local[f.SHA] = name
	}
	staged := map[string]string{}
	defer func() {
		for _, tmp := range staged {
			root.Remove(tmp)
		}
	}()
	for name, want := range next {
		if old[name] == want {
			continue
		}
		var src *os.File
		if path := blobs[want.SHA]; path != "" {
			src, _, err = openChecked(path, nil)
		} else {
			src, err = syncOpen(root, local[want.SHA])
		}
		if err != nil {
			return err
		}
		tmp := syncTemp + syncID()
		dst, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			staged[name] = tmp
			err = syncSave(ctx, src, dst, want)
		}
		src.Close()
		if err != nil {
			return err
		}
		if err := markDownload(filepath.Join(j.value, tmp)); err != nil {
			return err
		}
	}
	union := maps.Clone(old)
	maps.Copy(union, next)
	for _, name := range slices.Sorted(maps.Keys(union)) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if old[name] == next[name] {
			continue
		}
		if err := installSync(ctx, root, dir, name, staged[name], old[name]); err != nil {
			return err
		}
	}
	return nil
}

func installSync(ctx context.Context, root *os.Root, dir, name, tmp string, old syncFile) error {
	parent, err := syncParent(root, name)
	if err != nil {
		return err
	}
	defer parent.Close()
	leaf := filepath.Base(name)
	rel := filepath.FromSlash(name)
	var moved string
	if old.SHA != "" {
		kind := "version"
		if tmp == "" {
			kind = "trash"
		}
		f, err := syncOpen(parent, leaf)
		if err != nil {
			return err
		}
		err = archiveSync(ctx, dir, name, kind, f, old)
		f.Close()
		if err != nil {
			return err
		}
		moved = syncTemp + syncID()
		if err := parent.Rename(leaf, moved); err != nil {
			return err
		}
		// Revalidate after the rename to catch an edit during archival.
		src, err := syncOpen(parent, moved)
		var got syncFile
		if err == nil {
			got, err = syncContent(ctx, src, old.Bytes, io.Discard)
			src.Close()
		}
		if err != nil || got != old {
			return rollbackSync(parent, leaf, moved, errors.New("file changed while syncing"))
		}
	}
	if tmp != "" {
		if err := root.Link(tmp, rel); err != nil {
			return rollbackSync(parent, leaf, moved, err)
		}
	}
	if moved != "" {
		return parent.Remove(moved)
	}
	return nil
}

func rollbackSync(parent *os.Root, leaf, moved string, cause error) error {
	if moved != "" {
		if err := parent.Link(moved, leaf); err != nil {
			return fmt.Errorf("%w (inspect %q for previous contents)", cause, filepath.Join(parent.Name(), moved))
		}
		if err := parent.Remove(moved); err != nil {
			return err
		}
	}
	return cause
}
