package core

import (
	"os"
	"path/filepath"
	"strings"
)

// ClearPartials drops idle SDK partials in an application-owned private inbox.
// Call only on explicit request. Concurrent writers in this process are skipped.
func ClearPartials(dir string) (int64, error) {
	dir, err := partialDir(dir)
	if err != nil || dir == "" {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".writing")
		if n := piecePayload(entry.Name()); piecesName(n) {
			path := filepath.Join(dir, n)
			if _, busy := writing.LoadOrStore(path, true); busy {
				continue
			}
			count, err := removePieces(path)
			writing.Delete(path)
			total += count
			if err != nil {
				return total, err
			}
			continue
		}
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

func piecesName(name string) bool {
	return len(name) == 72 && name[0] == '.' && strings.HasSuffix(name, ".pieces") && validDigest(name[1:65])
}
func piecePayload(name string) string {
	return strings.TrimSuffix(strings.TrimSuffix(name, ".map.tmp"), ".map")
}
func removeTempMap(path string) error {
	p := path + ".map.tmp"
	st, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return ErrFile
	}
	return os.Remove(p)
}
func removePieces(path string) (int64, error) {
	if err := removeTempMap(path); err != nil {
		return 0, err
	}
	var n int64
	st, err := os.Lstat(path)
	if err == nil {
		if st.Mode().IsRegular() {
			n = st.Size()
			err = os.Remove(path)
		} else if st.IsDir() {
			if p, e := readMap(path); e == nil {
				n = p.Done
			}
			err = os.RemoveAll(path)
		} else {
			return 0, ErrFile
		}
	}
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if err = os.Remove(path + ".map"); os.IsNotExist(err) {
		err = nil
	}
	return n, err
}
func ListPartials(dir string) ([]Partial, error) {
	dir, err := partialDir(dir)
	if err != nil || dir == "" {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var result []Partial
	for _, entry := range entries {
		if !piecesName(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if _, busy := writing.Load(path); busy {
			continue
		}
		p, err := readMap(path)
		if _, busy := writing.Load(path); !busy && err == nil {
			result = append(result, p.Partial)
		}
	}
	return result, nil
}
func DiscardPartial(dir, key string) error {
	if !validDigest(key) {
		return ErrFile
	}
	dir, err := partialDir(dir)
	if err != nil || dir == "" {
		return err
	}
	path := filepath.Join(dir, "."+key+".pieces")
	if _, busy := writing.LoadOrStore(path, true); busy {
		return ErrBusy
	}
	defer writing.Delete(path)
	_, err = removePieces(path)
	return err
}

func partialDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", ErrFile
	}
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", ErrFile
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return dir, nil
}
