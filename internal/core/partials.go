package core

import (
	"os"
	"path/filepath"
	"strings"
)

// ClearPartials drops idle SDK partials in an application-owned private inbox.
// Call only on explicit request. Concurrent writers in this process are skipped.
func ClearPartials(dir string) (int64, error) {
	if !filepath.IsAbs(dir) {
		return 0, ErrFile
	}
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !st.IsDir() {
		return 0, ErrFile
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".writing")
		if len(name) != 70 || name[0] != '.' || !strings.HasSuffix(name, ".part") || !validDigest(name[1:65]) {
			continue
		}
		path := filepath.Join(dir, name)
		if _, busy := writing.LoadOrStore(path, true); busy {
			continue
		}
		n, err := removePartial(path)
		writing.Delete(path)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// Caller owns writing[path]. Never follow a symlink or remove a directory.
func removePartial(path string) (int64, error) {
	var n int64
	for _, p := range []string{path, path + ".writing"} {
		st, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return n, err
		}
		if !st.Mode().IsRegular() {
			break
		}
		if err = os.Remove(p); err != nil {
			return n, err
		}
		if p == path {
			n = st.Size()
		}
	}
	return n, nil
}
