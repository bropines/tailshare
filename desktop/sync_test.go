package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/bropines/tailshare"
)

func TestSyncIncremental(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tree")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	j, err := makeFolderJob("peer", dir)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	file := filepath.Join(dir, "docs", "hello")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	check := func(full, dry bool, want int, reject error) {
		t.Helper()
		count := 0
		err := syncPush(context.Background(), j, state, full, dry, io.Discard, func(items []tailshare.Item) error {
			count = len(items)
			for _, item := range items {
				if item.Dir {
					continue
				}
				if item.Name != "tree/docs/hello" {
					t.Fatal(item.Name)
				}
				f, err := item.Open()
				if err != nil {
					t.Fatal(err)
				}
				f.Close()
			}
			return reject
		})
		if !errors.Is(err, reject) || count != want {
			t.Fatalf("entries %d, want %d, error %v", count, want, err)
		}
	}
	check(false, true, 0, nil)
	check(false, false, 3, tailshare.ErrRejected)
	check(false, false, 3, nil)
	check(false, false, 0, nil)
	write("second")
	check(false, false, 1, nil)
	check(true, false, 3, nil)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	check(false, false, 0, nil)
	write("second")
	check(false, false, 1, nil)
	if err := os.Symlink(file, filepath.Join(dir, "link")); err == nil {
		if err := syncPush(context.Background(), j, state, false, true, io.Discard, nil); err == nil {
			t.Fatal("symlink accepted")
		}
	}
}

func TestSyncInboxRules(t *testing.T) {
	for _, args := range [][]string{{"inbox", "--peer", "peer", "--accept"}, {"inbox", "--peer", "peer", "--max-bytes", "100"}, {"inbox", "--accept", "--max-bytes", "100"}, {"inbox", "--accept", "--max-bytes", "100", "--peer", "peer", "--stdout"}} {
		if err := runSync(context.Background(), args); !errors.Is(err, errUsage) {
			t.Fatal(args, err)
		}
	}
}

func TestSyncBoundedDepth(t *testing.T) {
	dir := t.TempDir()
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	j, err := makeFolderJob("peer", root)
	if err != nil {
		t.Fatal(err)
	}
	p := root
	for range 32 {
		p = filepath.Join(p, "d")
	}
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	if err := syncPush(context.Background(), j, filepath.Join(t.TempDir(), "state"), false, true, io.Discard, nil); err == nil {
		t.Fatal("oversized tree accepted")
	}
}

func TestSyncOtherProfile(t *testing.T) {
	base := t.TempDir()
	profiles := filepath.Join(base, "TailShare")
	other := filepath.Join(profiles, "lan")
	for _, dir := range []string{other, filepath.Join(profiles, "active")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, root := range []string{base, other} {
		j, err := makeFolderJob("peer", root)
		if err != nil {
			t.Fatal(err)
		}
		if syncPushProtected(t.Context(), j, filepath.Join(profiles, "active", "state"), profiles, false, true, io.Discard, nil) == nil {
			t.Fatal("exposed another profile")
		}
	}
}
