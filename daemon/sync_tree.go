package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/internal/core"
)

type syncTree map[string]syncFile

type syncFile struct {
	SHA   string
	Bytes int64
}

const syncTreeMax = 4095

func validTreePart(part string) bool {
	return core.ValidSyncName(part) && !reservedSyncName(part)
}

// A misconfigured sync root must never export another peer's partials.
func reservedSyncName(part string) bool {
	if core.ReservedProfileName(part) {
		return true
	}
	key := strings.ToLower(part)
	if strings.HasPrefix(key, ".ts-write-") || strings.HasPrefix(key, ".ts-sync-") || strings.HasPrefix(key, ".sync-payload-") {
		return true
	}
	if len(key) <= 65 || key[0] != '.' || !validPin(key[1:65]) {
		return false
	}
	switch key[65:] {
	case ".part", ".part.writing", ".pieces", ".pieces.map", ".pieces.map.tmp":
		return true
	}
	return false
}

// Validate every implicit directory as well as file paths. Refuse trees
// whose meaning depends on case sensitivity, the path separator or OS.
func (tree syncTree) validate() error { return tree.checkLimit(1 << 40) }
func (tree syncTree) checkLimit(left int64) error {
	if tree == nil || len(tree) > syncTreeMax {
		return ts.ErrFile
	}
	nodes := make(map[string]string)
	lengths := make(map[string]int64)
	for name, file := range tree {
		if len(name) > 1024 || strings.Count(name, "/") >= 32 || !fs.ValidPath(name) || !validPin(file.SHA) || file.Bytes < 0 || file.Bytes > left {
			return ts.ErrFile
		}
		if n, ok := lengths[file.SHA]; ok && n != file.Bytes {
			return ts.ErrFile
		}
		lengths[file.SHA] = file.Bytes
		left -= file.Bytes
		prefix := ""
		for part := range strings.SplitSeq(name, "/") {
			if !validTreePart(part) {
				return ts.ErrFile
			}
			prefix += part
			if prefix != name {
				if _, ok := tree[prefix]; ok {
					return ts.ErrFile
				}
			}
			key := strings.ToUpper(prefix)
			if other, ok := nodes[key]; ok && other != prefix {
				return ts.ErrFile
			}
			nodes[key] = prefix
			if len(nodes) > syncTreeMax {
				return ts.ErrFile
			}
			prefix += "/"
		}
	}
	return nil
}

func treeRoot(t *syncTask) (*os.Root, error) {
	root, err := os.OpenRoot(t.plan.Directory)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, t.root) {
		root.Close()
		return nil, ts.ErrFile
	}
	return root, nil
}

func (s *Service) treeAllowed(ctx context.Context, t *syncTask) error {
	if err := s.syncAllowed(ctx, t.plan); err != nil {
		return err
	}
	current, err := os.Lstat(t.plan.Directory)
	if err != nil || !os.SameFile(current, t.root) {
		return ts.ErrFile
	}
	return nil
}

func (s *Service) scanTree(ctx context.Context, t *syncTask) (syncTree, error) {
	if err := s.treeAllowed(ctx, t); err != nil {
		return nil, err
	}
	root, err := treeRoot(t)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tree := syncTree{}
	buf := make([]byte, 64<<10)
	left, count := t.plan.MaxBytes, 0
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		d, err := root.OpenFile(dir, syncReadFlags, 0)
		if err != nil {
			return err
		}
		defer d.Close()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := d.ReadDir(64)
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
				if count > syncTreeMax || depth > 32 || len(name) > 1024 || !validTreePart(entry.Name()) {
					return ts.ErrFile
				}
				st, err := root.Lstat(rel)
				if err != nil {
					return err
				}
				if st.IsDir() {
					if err = walk(rel, depth+1); err != nil {
						return err
					}
					continue
				}
				if !st.Mode().IsRegular() || st.Size() < 0 || st.Size() > left {
					return ts.ErrFile
				}
				if err = s.syncFileAllowed(ctx, t, name, st.Size(), true); err != nil {
					return err
				}
				left -= st.Size()
				sum, err := scanFile(ctx, root, rel, st, buf, nil, nil)
				if err != nil {
					return err
				}
				tree[name] = syncFile{sum, st.Size()}
			}
		}
	}
	if err = walk(".", 1); err != nil {
		return nil, err
	}
	if err = s.treeAllowed(ctx, t); err != nil {
		return nil, err
	}
	return tree, tree.validate()
}

// Walk one parent at a time so an existing symlink inside an approved
// tree cannot redirect an update to a different file in the same tree.
func treeParents(root *os.Root, name string, create bool) error {
	dir := "."
	for part := range strings.SplitSeq(filepath.Dir(name), string(os.PathSeparator)) {
		dir = filepath.Join(dir, part)
		st, err := root.Lstat(dir)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = root.Mkdir(dir, 0700); err != nil {
				return err
			}
			if err = syncTreeDir(root, filepath.Dir(dir)); err != nil {
				return err
			}
			continue
		}
		if err != nil || !st.IsDir() {
			return ts.ErrFile
		}
	}
	return nil
}

func syncTreeDir(root *os.Root, dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func treeRead(ctx context.Context, root *os.Root, name string, want syncFile, buf []byte, out io.Writer, prefix *syncPrefix) (os.FileInfo, error) {
	if err := treeParents(root, name, false); err != nil {
		return nil, err
	}
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() != want.Bytes {
		return nil, ts.ErrFile
	}
	hash, err := scanFile(ctx, root, name, st, buf, out, prefix)
	if err != nil {
		return nil, err
	}
	if hash != want.SHA {
		return nil, ts.ErrFile
	}
	return st, nil
}

// Copy into a new private file. Never link to incoming files or to live
// originals, since either can be edited in place after the exchange.
func treeCopy(ctx context.Context, src, dst *os.Root, from, to string, want syncFile, buf []byte) error {
	f, err := dst.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = treeRead(ctx, src, from, want, buf, f, nil)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		dst.Remove(to)
	}
	return err
}

func backupName(name string, file syncFile) string { return syncDigest(name) + "-" + file.SHA + ".bak" }

// Retain immutable versions outside the shared directory. Never evict
// history automatically, including when a peer repeatedly overwrites.
func (s *Service) backupTree(ctx context.Context, t *syncTask, root *os.Root, changed []string, old syncTree, buf []byte) error {
	if len(changed) == 0 {
		return nil
	}
	path := t.path + ".versions"
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	versions, err := openHistory(path)
	if err != nil {
		return err
	}
	defer versions.Close()
	missing, err := historyPlan(ctx, t, versions, changed, old, true)
	if err != nil {
		return err
	}
	for _, name := range changed {
		if _, ok := missing[name]; ok {
			continue
		}
		if _, err := treeRead(ctx, versions, backupName(name, old[name]), old[name], buf, nil, nil); err != nil {
			return err
		}
	}
	for _, name := range changed {
		if _, ok := missing[name]; !ok {
			continue
		}
		if err := s.treeAllowed(ctx, t); err != nil {
			return err
		}
		file := old[name]
		temp := ".pending-" + rand.Text()
		if err := treeCopy(ctx, root, versions, filepath.FromSlash(name), temp, file, buf); err != nil {
			return err
		}
		err := versions.Link(temp, backupName(name, file))
		removeErr := versions.Remove(temp)
		if err != nil {
			return err
		}
		if removeErr != nil {
			return removeErr
		}
	}
	if err = syncTreeDir(versions, "."); err != nil {
		return err
	}
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	return syncTreeDir(parent, ".")
}

func (s *Service) treeUpdateAllowed(ctx context.Context, t *syncTask, name string, size int64) error {
	if err := s.treeAllowed(ctx, t); err != nil {
		return err
	}
	return s.syncFileAllowed(ctx, t, name, size, false)
}

func (s *Service) stageTreeFile(ctx context.Context, t *syncTask, root *os.Root, stage string, file syncFile, local, blobs map[string]string, buf []byte) error {
	src := root
	from := filepath.FromSlash(local[file.SHA])
	if from == "" {
		path := blobs[file.SHA]
		if !filepath.IsAbs(path) {
			return ts.ErrFile
		}
		var err error
		src, err = os.OpenRoot(filepath.Dir(path))
		if err != nil {
			return err
		}
		defer src.Close()
		from = filepath.Base(path)
	}
	if err := treeCopy(ctx, src, root, from, stage, file, buf); err != nil {
		return err
	}
	if mark := s.cfg.Engine.MarkFile; mark != nil {
		if err := s.treeAllowed(ctx, t); err != nil {
			return err
		}
		if err := mark(filepath.Join(t.plan.Directory, stage)); err != nil {
			return err
		}
	}
	return nil
}

// Stage every payload and preserve every displaced version before the
// first visible change. Publication is atomic per file, not per tree.
// The host must exclude concurrent writers and mounts within the root.
func (s *Service) applyTree(ctx context.Context, t *syncTask, old, next syncTree, blobs map[string]string) error {
	if old.checkLimit(t.plan.MaxBytes) != nil || next.checkLimit(t.plan.MaxBytes) != nil {
		return ts.ErrFile
	}
	now, err := s.scanTree(ctx, t)
	if err != nil {
		return err
	}
	if !maps.Equal(old, now) {
		return ts.ErrFile
	}
	if maps.Equal(old, next) {
		return nil
	}
	root, err := treeRoot(t)
	if err != nil {
		return err
	}
	defer root.Close()
	local := make(map[string]string)
	var changed, removed, updates []string
	for _, name := range slices.Sorted(maps.Keys(old)) {
		file := old[name]
		local[file.SHA] = name
		if dest, ok := next[name]; !ok || dest != file {
			changed = append(changed, name)
			if !ok {
				if err = s.treeUpdateAllowed(ctx, t, name, file.Bytes); err != nil {
					return err
				}
				removed = append(removed, name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(next)) {
		if old[name] != next[name] {
			if err = s.treeUpdateAllowed(ctx, t, name, next[name].Bytes); err != nil {
				return err
			}
			updates = append(updates, name)
		}
	}
	buf := make([]byte, 64<<10)
	staged := make(map[string]string)
	verified := make(map[string]os.FileInfo)
	defer func() {
		for _, stage := range staged {
			root.Remove(stage)
		}
	}()
	for _, name := range updates {
		file := next[name]
		if err = s.treeUpdateAllowed(ctx, t, name, file.Bytes); err != nil {
			return err
		}
		stage := ".ts-sync-" + rand.Text()
		staged[name] = stage
		if err = s.stageTreeFile(ctx, t, root, stage, file, local, blobs, buf); err != nil {
			return err
		}
		verified[name], err = treeRead(ctx, root, stage, file, buf, nil, nil)
		if err != nil {
			return err
		}
	}
	if err = s.backupTree(ctx, t, root, changed, old, buf); err != nil {
		return err
	}
	for _, name := range updates {
		if err = s.treeUpdateAllowed(ctx, t, name, next[name].Bytes); err != nil {
			return err
		}
		path := filepath.FromSlash(name)
		if err = treeParents(root, path, true); err != nil {
			return err
		}
		if _, ok := old[name]; !ok {
			if _, err = root.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return ts.ErrFile
			}
		}
	}
	// Install additions and replacements before propagating deletions.
	for _, name := range append(updates, removed...) {
		path := filepath.FromSlash(name)
		before, exists := old[name]
		after, write := next[name]
		size := after.Bytes
		if !write {
			size = before.Bytes
		}
		if err = s.treeUpdateAllowed(ctx, t, name, size); err != nil {
			return err
		}
		var original os.FileInfo
		if exists {
			original, err = treeRead(ctx, root, path, before, buf, nil, nil)
			if err != nil {
				return err
			}
		}
		if err = s.treeUpdateAllowed(ctx, t, name, size); err != nil {
			return err
		}
		if err = treeParents(root, path, false); err != nil {
			return err
		}
		if exists {
			st, e := root.Lstat(path)
			if e != nil || !os.SameFile(original, st) || st.Size() != original.Size() || !st.ModTime().Equal(original.ModTime()) {
				return ts.ErrFile
			}
		}
		if write {
			st, e := root.Lstat(staged[name])
			v := verified[name]
			if e != nil || !os.SameFile(st, v) || st.Size() != v.Size() || !st.ModTime().Equal(v.ModTime()) {
				return ts.ErrFile
			}
		}
		switch {
		case !write:
			err = root.Remove(path)
		case exists:
			err = root.Rename(staged[name], path)
		default:
			err = root.Link(staged[name], path)
			if err == nil {
				err = root.Remove(staged[name])
			}
		}
		if err != nil {
			return err
		}
		delete(staged, name)
		if err = syncTreeDir(root, filepath.Dir(path)); err != nil {
			return err
		}
	}
	return syncTreeDir(root, ".")
}

// preflightHistory is read-only. Recheck under the same plan lease at commit.
func preflightHistory(ctx context.Context, t *syncTask, old, next syncTree) error {
	var changed []string
	for name, file := range old {
		if next[name] != file {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	versions, err := openHistory(t.path + ".versions")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if versions != nil {
		defer versions.Close()
	}
	_, err = historyPlan(ctx, t, versions, changed, old, false)
	return err
}

func historyPlan(ctx context.Context, t *syncTask, versions *os.Root, changed []string, old syncTree, commit bool) (map[string]bool, error) {
	entries, err := historyEntries(versions)
	if err != nil {
		return nil, err
	}
	left, limit := t.plan.MaxBytes, syncTreeMax
	if cfg := t.plan.TwoWay; cfg != nil {
		if cfg.HistoryBytes > 0 {
			left = cfg.HistoryBytes
		}
		if cfg.HistoryEntries > 0 {
			limit = cfg.HistoryEntries
		}
	}
	count := 0
	existing := make(map[string]int64, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := versions.Lstat(entry.Name())
		if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
			return nil, ts.ErrFile
		}
		// Only the private versions directory reserves these names. An
		// already published .bak hard link survives removal of the stage.
		if suffix, ok := strings.CutPrefix(entry.Name(), ".pending-"); ok && suffix != "" {
			if commit {
				if err := versions.Remove(entry.Name()); err != nil {
					return nil, err
				}
			}
			continue
		}
		count++
		if count > limit || info.Size() > left {
			return nil, ts.ErrFile
		}
		left -= info.Size()
		existing[entry.Name()] = info.Size()
	}
	missing := make(map[string]bool)
	for _, name := range changed {
		file := old[name]
		key := backupName(name, file)
		if size, ok := existing[key]; !ok {
			count++
			left -= file.Bytes
			if count > limit || left < 0 {
				return nil, ts.ErrFile
			}
			missing[name] = true
		} else if size != file.Bytes {
			return nil, ts.ErrFile
		}
	}

	return missing, nil
}
