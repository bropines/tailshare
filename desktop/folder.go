package main

import (
	"archive/zip"
	"context"
	"errors"
	"golang.org/x/text/unicode/norm"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var reserved = regexp.MustCompile("(?i)^(CON|PRN|AUX|NUL|CLOCK\\$|CONIN\\$|CONOUT\\$|COM[0-9¹²³]|LPT[0-9¹²³])$")

func portablePart(s string) bool {
	if s == "" || len(s) > 240 || !utf8.ValidString(s) || strings.TrimSpace(s) != s || strings.HasSuffix(s, ".") || strings.ContainsAny(s, "\\/:*?\"<>|") || reserved.MatchString(strings.TrimSpace(strings.SplitN(s, ".", 2)[0])) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return false
		}
	}
	return true
}
func makeFolderJob(id, path string) (job, error) {
	p, err := filepath.Abs(path)
	if err != nil || path == "" {
		return job{}, errors.New("invalid folder")
	}
	info, err := os.Lstat(p)
	if err != nil {
		return job{}, err
	}
	if !info.IsDir() || !portablePart(info.Name()) || filepath.Dir(p) == p {
		return job{}, errors.New("choose a regular folder with a portable name")
	}
	// Retain the handle-derived identity. On Windows Lstat may resolve its
	// file index lazily, after the queued directory has been replaced.
	f, err := os.Open(p)
	if err != nil {
		return job{}, err
	}
	defer f.Close()
	snapshot, err := f.Stat()
	if err != nil || !snapshot.IsDir() || !os.SameFile(snapshot, info) {
		return job{}, errors.New("folder changed")
	}
	return job{cmd: "folder", id: id, value: p, source: snapshot}, nil
}

type limitedArchive struct {
	out  io.Writer
	left int64
}

func (a *limitedArchive) Write(b []byte) (int, error) {
	if int64(len(b)) > a.left {
		return 0, errors.New("ZIP exceeds 2 GiB")
	}
	n, e := a.out.Write(b)
	a.left -= int64(n)
	return n, e
}
func folderZip(ctx context.Context, path string) (string, func(), error) {
	j, err := makeFolderJob("", path)
	if err != nil {
		return "", nil, err
	}
	return zipJob(ctx, j)
}
func zipJob(ctx context.Context, j job) (string, func(), error) {
	root, err := os.OpenRoot(j.value)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	st, err := root.Stat(".")
	if err != nil || !os.SameFile(st, j.source) {
		return "", nil, errors.New("folder changed")
	}
	tmp, err := os.MkdirTemp(storageRoot, "tailshare-")
	if err != nil {
		return "", nil, err
	}
	dest := filepath.Join(tmp, j.source.Name()+".zip")
	cleanup := func() { os.Remove(dest); os.Remove(tmp) }
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		os.Remove(tmp)
		return "", nil, err
	}
	zw := zip.NewWriter(&limitedArchive{f, 2 << 30})
	seen := map[string]bool{}
	remaining := int64(2 << 30)
	buf := make([]byte, 128<<10)
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if path == "." {
			return nil
		}
		key := strings.ToUpper(norm.NFC.String(path))
		if len(seen) >= 4096 || len(path) > 1024 || seen[key] || !portablePart(d.Name()) {
			return errors.New("unsafe, duplicate or excessive folder entries")
		}
		seen[key] = true
		// On Windows UNC paths DirEntry.Info can lack a stable file index.
		info, err := root.Lstat(filepath.FromSlash(path))
		if err != nil {
			return err
		}
		if info.IsDir() {
			if tmpInfo, err := os.Stat(tmp); err == nil && os.SameFile(tmpInfo, info) {
				return errors.New("cannot archive temporary storage into itself")
			}
			_, err = zw.Create(path + "/")
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > remaining {
			return errors.New("special file, link or folder over 2 GiB")
		}
		src, err := root.Open(filepath.FromSlash(path))
		if err != nil {
			return err
		}
		defer src.Close()
		same := func() bool {
			now, e := src.Stat()
			return e == nil && now.Mode().IsRegular() && os.SameFile(now, info) && now.Size() == info.Size() && now.ModTime() == info.ModTime()
		}
		if !same() {
			return errors.New("folder contents changed")
		}
		out, err := zw.CreateHeader(&zip.FileHeader{Name: path, Method: zip.Store})
		if err != nil {
			return err
		}
		remaining -= info.Size()
		for left := info.Size(); left > 0; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := io.ReadFull(src, buf[:min(int64(len(buf)), left)])
			if err != nil {
				return err
			}
			if _, err = out.Write(buf[:n]); err != nil {
				return err
			}
			left -= int64(n)
		}
		if !same() {
			return errors.New("folder contents changed")
		}
		return nil
	})
	if err == nil && len(seen) == 0 {
		err = errors.New("empty folder")
	}
	if e := zw.Close(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return dest, cleanup, nil
}
