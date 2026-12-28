package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bropines/tailshare"
	"golang.org/x/text/unicode/norm"
)

func combine(jobs []job) job {
	if len(jobs) == 1 {
		return jobs[0]
	}
	return job{cmd: "files", id: jobs[0].id, value: jobs[0].value, parts: jobs}
}

func gather(id string, paths []string, allowFolders bool) (job, error) {
	if len(paths) == 0 || len(paths) > 4096 {
		return job{}, errors.New("выберите от 1 до 4096 объектов")
	}
	jobs := make([]job, 0, len(paths))
	for _, path := range paths {
		if allowFolders {
			info, err := os.Lstat(path)
			if err != nil {
				return job{}, err
			}
			if info.IsDir() {
				j, err := makeFolderJob(id, path)
				if err != nil {
					return job{}, err
				}
				jobs = append(jobs, j)
				continue
			}
		}
		info, err := regularFile(path)
		if err != nil {
			return job{}, err
		}
		jobs = append(jobs, job{cmd: "file", id: id, value: path, source: info})
	}
	return combine(jobs), nil
}

// Keep handles to the selected roots alive for all manifest reads, retries
// and parallel chunks. Reopen individual files relative to those handles.
func (j job) withManifest(ctx context.Context, send func([]tailshare.Item) error) error {
	var items []tailshare.Item
	var roots []*os.Root
	defer func() {
		for _, r := range roots {
			r.Close()
		}
	}()
	seen := map[string]bool{}
	add := func(item tailshare.Item) error {
		key := strings.ToUpper(norm.NFC.String(item.Name))
		if len(items) >= 4096 || len(item.Name) > 1024 || strings.Count(item.Name, "/") >= 32 || seen[key] || !portablePart(filepath.Base(item.Name)) {
			return errors.New("unsafe, duplicate or excessive batch entries")
		}
		seen[key] = true
		items = append(items, item)
		return nil
	}
	jobs := j.parts
	if j.cmd == "folder" {
		jobs = []job{j}
	}
	for _, part := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if part.cmd == "file" {
			err := add(tailshare.Item{Name: filepath.Base(part.value), Open: func() (*os.File, error) {
				f, _, err := openChecked(part.value, part.source)
				return f, err
			}})
			if err != nil {
				return err
			}
			continue
		}
		root, err := os.OpenRoot(part.value)
		if err != nil {
			return err
		}
		roots = append(roots, root)
		st, err := root.Stat(".")
		if err != nil || !os.SameFile(st, part.source) {
			return errors.New("folder changed")
		}
		err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			name := part.source.Name()
			if path != "." {
				name += "/" + path
			}
			rel := filepath.FromSlash(path)
			info, err := root.Lstat(rel)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return add(tailshare.Item{Name: name, Dir: true})
			}
			if !info.Mode().IsRegular() {
				return errors.New("special file or link in selected folder")
			}
			open := func() (*os.File, error) { return checkedChild(root, rel, info) }
			f, err := open()
			if err != nil {
				return err
			}
			// Capture the handle identity on Windows before releasing it.
			info, err = f.Stat()
			f.Close()
			if err != nil {
				return err
			}
			return add(tailshare.Item{Name: name, Open: open})
		})
		if err != nil {
			return err
		}
	}
	return send(items)
}

func checkedChild(root *os.Root, rel string, expected os.FileInfo) (*os.File, error) {
	before, err := root.Lstat(rel)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errors.New("invalid or missing entry")
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	now, err := f.Stat()
	if err != nil || !now.Mode().IsRegular() || !os.SameFile(now, before) || !os.SameFile(now, expected) || now.Size() != expected.Size() || !now.ModTime().Equal(expected.ModTime()) {
		f.Close()
		return nil, errors.New("folder contents changed")
	}
	return f, nil
}

// Never merge a received tree into an existing directory. On error leave a
// partial copy in the chosen folder rather than recursively deleting user data.
func exportBatch(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil || !st.IsDir() {
		return errors.New("missing batch")
	}
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer from.Close()
	if s, err := from.Stat("."); err != nil || !os.SameFile(s, st) {
		return errors.New("batch changed")
	}
	if err = os.Mkdir(dst, 0700); err != nil {
		return err
	}
	to, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer to.Close()
	destInfo, err := to.Stat(".")
	if err != nil {
		return err
	}
	return fs.WalkDir(from.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		rel := filepath.FromSlash(path)
		info, err := from.Lstat(rel)
		if err != nil {
			return err
		}
		if info.IsDir() {
			if os.SameFile(info, destInfo) {
				return errors.New("destination inside source")
			}
			return to.Mkdir(rel, 0700)
		}
		f, err := checkedChild(from, rel, info)
		if err != nil {
			return err
		}
		defer f.Close()
		out, err := to.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err = markDownload(out.Name()); err == nil {
			_, err = io.Copy(out, f)
		}
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			to.Remove(rel)
		}
		return err
	})
}
