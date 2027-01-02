// SPDX-License-Identifier: BSD-3-Clause
package tsnet

import (
	"crypto/tls"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/internal/core"
	"github.com/bropines/tailshare/transport/local/profileacl"
)

func PrivateDir(dir string) error {
	if !filepath.IsAbs(dir) || os.MkdirAll(dir, 0700) != nil {
		return ErrConfig
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return ErrConfig
	}
	f, err := os.Open(dir)
	if err != nil {
		return ErrConfig
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !profileacl.Private(f, opened) {
		return ErrConfig
	}
	return nil
}

func prepare(root string) (*os.File, error) {
	if PrivateDir(root) != nil {
		return nil, ErrConfig
	}
	path := filepath.Join(root, "lock")
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return nil, ErrConfig
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, ErrConfig
	}
	if !exclusive(f) {
		f.Close()
		return nil, ErrConfig
	}
	if err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return ErrConfig
		}
		st, err := d.Info()
		if err != nil || (!st.IsDir() && !st.Mode().IsRegular()) {
			return ErrConfig
		}
		if path == root {
			return nil
		}
		child, err := os.Open(path)
		if err != nil {
			return ErrConfig
		}
		defer child.Close()
		opened, err := child.Stat()
		if err != nil || !os.SameFile(st, opened) || !profileacl.Private(child, opened) {
			return ErrConfig
		}
		return nil
	}); err != nil {
		f.Close()
		return nil, ErrConfig
	}
	return f, nil
}

func readAuth(path string) (string, os.FileInfo, error) {
	if path == "" {
		return "", nil, nil
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4096 {
		return "", nil, ErrConfig
	}
	f, err := openRead(path)
	if err != nil {
		return "", nil, ErrConfig
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !profileacl.Private(f, opened) {
		return "", nil, ErrConfig
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	defer clear(data)
	if err != nil || len(data) > 4096 {
		return "", nil, ErrConfig
	}
	key := strings.TrimSpace(string(data))
	if key == "" || strings.HasPrefix(key, "tskey-client") || strings.HasPrefix(key, "tskey-api") {
		return "", nil, ErrConfig
	}
	for _, r := range key {
		if r <= 32 || r >= 127 {
			return "", nil, ErrConfig
		}
	}
	return key, opened, nil
}

// Secret protects the node's state and enrollment credential even if a
// file is selected through a different directory entry. Fail closed on I/O errors.
func (n *Node) Secret(st os.FileInfo) bool {
	if st == nil || (n.key != nil && os.SameFile(n.key, st)) {
		return true
	}
	return filepath.WalkDir(n.root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if os.SameFile(st, info) {
			return errors.New("protected")
		}
		return nil
	}) != nil
}

// Identity opens only a private, regular, unlinked PEM in a trusted profile.
func Identity(profile string) (tls.Certificate, error) {
	if PrivateDir(profile) != nil {
		return tls.Certificate{}, ErrConfig
	}
	path := filepath.Join(profile, "identity.pem")
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if _, err := ts.LoadIdentity(path); err != nil {
			return tls.Certificate{}, ErrConfig
		}
		st, err = os.Lstat(path)
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 65536 {
		return tls.Certificate{}, ErrConfig
	}
	f, err := openRead(path)
	if err != nil {
		return tls.Certificate{}, ErrConfig
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !profileacl.Private(f, opened) {
		return tls.Certificate{}, ErrConfig
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	defer clear(data)
	if err != nil || len(data) > 65536 {
		return tls.Certificate{}, ErrConfig
	}
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, ErrConfig
	}
	return cert, nil
}

// OpenSource permits an ordinary caller-selected file outside the private
// profile. Reject aliases, hardlinks, redirected descriptors and special files.
func (n *Node) OpenSource(path, profile string) (*os.File, error) {
	if !filepath.IsAbs(path) || !filepath.IsAbs(profile) {
		return nil, ErrConfig
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, ErrConfig
	}
	root, err := os.Stat(profile)
	if err != nil || !root.IsDir() {
		return nil, ErrConfig
	}
	src, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, ErrConfig
	}
	if !core.PublicTree(filepath.Dir(src)) {
		return nil, ErrConfig
	}
	for parent := filepath.Dir(src); ; parent = filepath.Dir(parent) {
		d, err := os.Stat(parent)
		if err != nil || os.SameFile(d, root) {
			return nil, ErrConfig
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	f, err := openRead(src)
	if err != nil {
		return nil, ErrConfig
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !core.SingleLink(f) || n.Secret(opened) {
		f.Close()
		return nil, ErrConfig
	}
	return f, nil
}
