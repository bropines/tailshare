//go:build linux || darwin

package local

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

func owner(st os.FileInfo) uint32 { return st.Sys().(*syscall.Stat_t).Uid }

func socketPath(path string) (string, error) {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) || path == "/" || strings.IndexByte(path, 0) >= 0 {
		return "", os.ErrInvalid
	}
	base := filepath.Dir(path)
	st, err := os.Lstat(base)
	if err != nil {
		return "", err
	}
	uid := uint32(os.Geteuid())
	if !st.IsDir() || st.Mode().Perm() != 0700 || owner(st) != uid {
		return "", os.ErrPermission
	}
	// Resolve system aliases such as macOS /var. Never operate on a socket in
	// a replaced final directory or below another user's mutable directory.
	dir, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	for p := dir; ; p = filepath.Dir(p) {
		d, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if !d.IsDir() || p == dir && !os.SameFile(st, d) || owner(d) != 0 && owner(d) != uid ||
			d.Mode().Perm()&0022 != 0 && d.Mode()&os.ModeSticky == 0 {
			return "", os.ErrPermission
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return filepath.Join(dir, filepath.Base(path)), nil
}

type ownedSocket struct {
	*net.UnixListener
	path string
	st   os.FileInfo
	once sync.Once
	err  error
}

func (l *ownedSocket) Close() error {
	l.once.Do(func() {
		l.err = l.UnixListener.Close()
		st, err := os.Lstat(l.path)
		if os.IsNotExist(err) {
			return
		}
		if err == nil && st.Mode()&os.ModeSocket != 0 && os.SameFile(st, l.st) {
			err = os.Remove(l.path)
		}
		if l.err == nil {
			l.err = err
		}
	})
	return l.err
}

func listen(path string) (net.Listener, error) {
	path, err := socketPath(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); err == nil {
		return nil, os.ErrExist
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSocket == 0 || owner(st) != uint32(os.Geteuid()) {
		l.Close()
		return nil, os.ErrPermission
	}
	sock := &ownedSocket{UnixListener: l, path: path, st: st}
	// The parent directory is already private. Avoid changing process umask.
	if err := os.Chmod(path, 0600); err != nil {
		sock.Close()
		return nil, err
	}
	if after, err := checkedSocket(path); err != nil || !os.SameFile(st, after) {
		sock.Close()
		return nil, os.ErrPermission
	}
	return sock, nil
}

func checkedSocket(path string) (os.FileInfo, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSocket == 0 || st.Mode().Perm() != 0600 || owner(st) != uint32(os.Geteuid()) {
		return nil, os.ErrPermission
	}
	return st, nil
}

func dial(ctx context.Context, path string) (net.Conn, error) {
	path, err := socketPath(path)
	if err != nil {
		return nil, err
	}
	before, err := checkedSocket(path)
	if err != nil {
		return nil, err
	}
	c, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	after, err := checkedSocket(path)
	if err != nil || !os.SameFile(before, after) {
		c.Close()
		return nil, os.ErrPermission
	}
	return c, nil
}

func peerAllowed(c net.Conn, _ bool) bool {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return false
	}
	var same bool
	err = raw.Control(func(fd uintptr) {
		uid, ok := peerUID(int(fd))
		same = ok && uid == uint32(os.Geteuid())
	})
	return err == nil && same
}
