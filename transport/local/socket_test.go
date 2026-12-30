//go:build linux || darwin

package local

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func refuse(t *testing.T, path string) {
	t.Helper()
	if l, err := NewListener(path); err == nil {
		l.Close()
		t.Fatal("listen", path)
	}
	if c, err := Dial(context.Background(), path); err == nil {
		c.Close()
		t.Fatal("dial", path)
	}
}

func TestUnixBoundary(t *testing.T) {
	path := testPath(t)
	dir := filepath.Dir(path)
	for _, p := range []string{"", "unix:thing", "127.0.0.1:1234", "@bad", dir + "/../bad", path + "\x00extra"} {
		refuse(t, p)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	refuse(t, path)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, path); err != nil {
		t.Fatal(err)
	}
	refuse(t, filepath.Join(path, "other"))
	refuse(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	refuse(t, path)
	if b, err := os.ReadFile(path); err != nil || string(b) != "existing" {
		t.Fatal("changed file", err)
	}
}

func TestUnixRestartAndReplacement(t *testing.T) {
	path := testPath(t)
	l, err := NewListener(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if st, err := os.Lstat(path); err != nil || st.Mode().Perm() != 0600 || st.Mode()&os.ModeSocket == 0 {
		t.Fatal(st, err)
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	refuse(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replacement, err := NewListener(path)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := checkedSocket(path); err != nil {
		t.Fatal("deleted replacement", err)
	}
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	stale.Close()
	refuse(t, path)
	if _, err := os.Lstat(path); err != nil {
		t.Fatal("deleted stale socket", err)
	}
}

func TestUIDReadFailure(t *testing.T) {
	if _, ok := peerUID(-1); ok {
		t.Fatal("invalid descriptor")
	}
}
