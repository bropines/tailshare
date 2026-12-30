package core

import (
	"runtime"
	"strings"
	"sync"
)

// dirLocks serializes transactions for a canonical directory, including
// across engines. The registry lock only protects membership and references.
// Waiters own references too, so a busy mutex can never be replaced.
type dirLocks struct {
	mu   sync.Mutex
	dirs map[string]*dirLock
}
type dirLock struct {
	mu   sync.Mutex
	refs int
}

// Normalize coordination keys only. Keep the original paths for filesystem calls.
func dirLockKey(dir string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		dir = strings.ToLower(dir)
	}
	return dir
}

func (d *dirLocks) lock(dir string) func() {
	dir = dirLockKey(dir)
	d.mu.Lock()
	if d.dirs == nil {
		d.dirs = make(map[string]*dirLock)
	}
	l := d.dirs[dir]
	if l == nil {
		l = &dirLock{}
		d.dirs[dir] = l
	}
	l.refs++
	d.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		d.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(d.dirs, dir)
		}
		d.mu.Unlock()
	}
}
