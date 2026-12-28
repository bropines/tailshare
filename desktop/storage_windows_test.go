package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPortableRoot(t *testing.T) {
	base := t.TempDir()
	if p, err := portableAt(base); p != "" || err != nil {
		t.Fatal(p, err)
	}
	if err := os.WriteFile(filepath.Join(base, "TailShare.portable"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := portableAt(base)
	if p != filepath.Join(base, "Data") || err != nil {
		t.Fatal(p, err)
	}
	old := storageRoot
	defer func() { storageRoot = old }()
	storageRoot = p
	if got, err := configDir("test"); err != nil || got != filepath.Join(p, "test") {
		t.Fatal(got, err)
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := portableAt(base); err == nil {
		t.Fatal("invalid Data fell back to installed profile")
	}
}
