package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

type node struct {
	fs.Inode
	entry
	dav      *bridge
	mu       sync.Mutex
	children map[string]entry
}

func (e entry) mode() uint32 {
	if e.dir {
		return syscall.S_IFDIR | 0500
	}
	return syscall.S_IFREG | 0400
}

func (n *node) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = n.mode()
	out.Size = uint64(n.size)
	return 0
}

// A signal in the reading process can trigger FUSE_INTERRUPT, even for
// ordinary Go runtime preemption. Preserve EINTR so the caller can retry.
func requestErrno(ctx context.Context) syscall.Errno {
	if ctx.Err() == context.Canceled {
		return syscall.EINTR
	}
	return syscall.EIO
}

// The bridge serves a fixed snapshot. Cache only successful directory listings.
func (n *node) list(ctx context.Context) (map[string]entry, syscall.Errno) {
	if !n.dir {
		return nil, syscall.ENOTDIR
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.dav.life.Err() != nil {
		return nil, syscall.EIO
	}
	if n.children == nil {
		rows, err := n.dav.list(ctx, n.path)
		if err != nil {
			return nil, requestErrno(ctx)
		}
		n.children = make(map[string]entry, len(rows))
		for _, e := range rows {
			n.children[strings.TrimSuffix(strings.TrimPrefix(e.path, n.path), "/")] = e
		}
	}
	return n.children, 0
}

func (n *node) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	children, errno := n.list(ctx)
	if errno != 0 {
		return nil, errno
	}
	e, ok := children[name]
	if !ok {
		return nil, syscall.ENOENT
	}
	out.Mode = e.mode()
	out.Size = uint64(e.size)
	return n.NewInode(ctx, &node{entry: e, dav: n.dav}, fs.StableAttr{Mode: e.mode() & syscall.S_IFMT}), 0
}

func (n *node) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	children, errno := n.list(ctx)
	if errno != 0 {
		return nil, errno
	}
	entries := make([]fuse.DirEntry, 0, len(children))
	for name, e := range children {
		entries = append(entries, fuse.DirEntry{Name: name, Mode: e.mode()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return fs.NewListDirStream(entries), 0
}

func (n *node) Open(_ context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&(syscall.O_ACCMODE|syscall.O_TRUNC|syscall.O_APPEND|syscall.O_CREAT) != 0 {
		return nil, 0, syscall.EROFS
	}
	if n.dir {
		return nil, 0, syscall.EISDIR
	}
	if n.dav.life.Err() != nil {
		return nil, 0, syscall.EIO
	}
	return nil, fuse.FOPEN_DIRECT_IO, 0
}

func (n *node) Read(ctx context.Context, _ fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	count, err := n.dav.read(ctx, n.entry, dest, off)
	if err != nil {
		return nil, requestErrno(ctx)
	}
	return fuse.ReadResultData(dest[:count]), 0
}

func mountDir(parent string) (string, error) {
	info, err := os.Lstat(parent)
	if err != nil || !filepath.IsAbs(parent) || filepath.Clean(parent) != parent || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", errors.New("XDG_RUNTIME_DIR must be an owned private directory (0700)")
	}
	return os.MkdirTemp(parent, "TailShare-")
}

func run() error {
	if len(os.Args) != 1 {
		return errors.New("pipe tailshare drive dav output to stdin without arguments")
	}
	if os.Geteuid() == 0 {
		return errors.New("run as a regular desktop user")
	}
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return errors.New("expected drive dav pipe on stdin")
	}
	in := bufio.NewReader(os.Stdin)
	dav, cancel, err := connect(context.Background(), in)
	if err != nil {
		return err
	}
	defer cancel()
	defer dav.client.CloseIdleConnections()
	go func() { in.ReadByte(); cancel() }() // Stop when the bridge exits.
	ctx, stop := signal.NotifyContext(dav.life, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	root := &node{entry: entry{dir: true}, dav: dav}
	if _, errno := root.list(ctx); errno != 0 {
		return errBridge
	}
	dir, err := mountDir(os.Getenv("XDG_RUNTIME_DIR"))
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	server, err := fs.Mount(dir, root, &fs.Options{
		MountOptions: fuse.MountOptions{Name: "tailshare", FsName: "TailShare", Options: []string{"ro", "nosuid", "nodev", "noexec", "default_permissions"}},
		UID:          uint32(os.Geteuid()), GID: uint32(os.Getegid()),
	})
	if err != nil {
		return err
	}
	fmt.Println(dir)
	done := make(chan struct{})
	go func() { server.Wait(); close(done) }()
	select {
	case <-ctx.Done():
		cancel()
		if err := server.Unmount(); err != nil {
			return fmt.Errorf("close open files and unmount %q with fusermount3 -u", dir)
		}
		<-done
	case <-done:
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
