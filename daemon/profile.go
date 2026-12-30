package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"

	ts "github.com/bropines/tailshare"
)

// A lease covers startup recovery and all queue I/O, including the final
// transition of in-flight jobs after cancellation. Close may be called by
// a host callback, so it must not wait on its own caller.
type profileLease struct {
	mu       sync.Mutex
	file     *os.File
	users    int
	closing  bool
	released chan struct{}
}

func lockProfile(dir string) (*profileLease, error) {
	if !filepath.IsAbs(dir) {
		return nil, ts.ErrFile
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return nil, ts.ErrFile
	}
	f, err := claimDirectory(dir)
	if err != nil {
		return nil, err
	}
	return &profileLease{file: f, released: make(chan struct{})}, nil
}

func (s *Service) beginWork() bool {
	l := s.lease
	if l == nil {
		return s.ctx.Err() == nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing || s.ctx.Err() != nil {
		return false
	}
	l.users++
	return true
}
func (s *Service) endWork() {
	if s.lease != nil {
		s.lease.release(false)
	}
}
func (l *profileLease) release(shutdown bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if shutdown {
		l.closing = true
	} else {
		l.users--
	}
	if l.closing && l.users == 0 && l.file != nil {
		l.file.Close()
		l.file = nil
		close(l.released)
	}
}

// ProfileReleased closes when the optional OS lock has been released.
// Returns nil if ExclusiveProfile is disabled. Call Close before waiting.
func (s *Service) ProfileReleased() <-chan struct{} {
	if s.lease == nil {
		return nil
	}
	return s.lease.released
}
