package main

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPairing(t *testing.T) {
	fp := strings.Repeat("3a", 32)
	for _, ip := range []string{"", "192.168.3.8"} {
		id := "nABC123"
		if ip != "" {
			id = "lan:" + ip
		}
		img, err := pairingPNG(id, fp, ip)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "pair.png")
		if err = os.WriteFile(path, img, 0600); err != nil {
			t.Fatal(err)
		}
		raw, err := readPairingImage(path)
		if err != nil {
			t.Fatal(err)
		}
		i, f, a, err := parsePairing(raw)
		if err != nil || i != id || f != fp || a != ip {
			t.Fatal(i, f, a, err)
		}
		for _, bad := range []string{raw + "&fp=" + fp, raw + "&x=1", raw + "#", strings.Replace(raw, "v=1", "v=2", 1), strings.Replace(raw, "pair?", "other?", 1), raw + "&ip=127.0.0.1"} {
			if _, _, _, err := parsePairing(bad); err == nil {
				t.Fatal(bad)
			}
		}
	}
	for _, a := range []string{"", "1.1.1.1", "127.0.0.1", "169.254.1.1", "100.64.1.1", "192.168.1.2"} {
		if _, err := pairingPNG("lan:192.168.1.1", fp, a); err == nil {
			t.Fatal(a)
		}
	}
}
func TestFolderZip(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "Фото 2026")
	if err := os.MkdirAll(filepath.Join(dir, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one.txt"), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := folderZip(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if filepath.Base(path) != "Фото 2026.zip" {
		t.Fatal(path)
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(z.File) != 2 || z.File[0].Name != "empty/" || z.File[1].Name != "one.txt" {
		t.Fatal(z.File)
	}
	f, err := z.File[1].Open()
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	f.Close()
	z.Close()
	if err != nil || string(b) != "one" {
		t.Fatal(b, err)
	}
	cleanup()
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err = folderZip(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(dir, "link")); err == nil {
		if _, _, err = folderZip(context.Background(), dir); err == nil {
			t.Fatal("symlink")
		}
	}
	for _, bad := range []string{".", "..", "nul.txt", "foo:bar", "a/b", "a\\b", "cOn", "x.", "a\u202eb"} {
		if portablePart(bad) {
			t.Fatal(bad)
		}
	}
}

func TestQueuedFolderReplacement(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "chosen")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	j, err := makeFolderJob("phone", path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path, filepath.Join(base, "old")); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "other.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, cleanup, err := zipJob(context.Background(), j); err == nil {
		cleanup()
		t.Fatal("accepted replaced folder")
	}
}
