package interop

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Neither of the release tags contained Partial v2, the SDK outbox or
// durable receipts. Use an immutable ancestor with the old on-disk formats.
const oldStore = "de985b1eecc570c570f1f7860aa9db232210bc71"
const upgradeSize = 9<<20 + 12345

func TestProfileUpgrade(t *testing.T) {
	if os.Getenv("INTEROP_RACE") == "1" {
		t.Setenv("GORACE", "atexit_sleep_ms=0 halt_on_error=1")
	}
	root, err := filepath.Abs("../..")
	require(t, err)
	current := buildFixture(t, root, "upgrade", "upgrade_store")
	prior := buildFixture(t, archive(t, root, oldStore, oldStore), "upgrade", "upgrade_store")
	variants := map[string]string{"v2": prior, "v2-eco": prior, "v2-coarse": prior}
	for tag, sha := range released {
		variants[tag] = buildFixture(t, archive(t, root, tag, sha), "upgrade", "upgrade_legacy")
	}
	for version, exe := range variants {
		t.Run("resume/"+version, func(t *testing.T) {
			dir, want := profile(t)
			invoke(t, exe, "pause", version, dir)
			var saved int64
			if exe == prior {
				var m struct{ Done, BlockSize int64 }
				readJSON(t, one(t, dir, "inbox", ".*.pieces.map"), &m)
				saved = m.Done
				if version != "v2" && m.BlockSize != 1<<20 {
					t.Fatal("missing saved eco geometry", m)
				}
			} else {
				st, err := os.Stat(one(t, dir, "inbox", ".*.part"))
				require(t, err)
				saved = st.Size()
			}
			if saved < 4<<20 || saved >= upgradeSize {
				t.Fatalf("invalid checkpoint %d", saved)
			}
			result := invoke(t, current, "resume", version, dir)
			var wire, unit int64
			_, err := fmt.Sscan(result, &wire, &unit)
			require(t, err)
			if exe == prior {
				expected := int64(4 << 20)
				if version == "v2-eco" {
					expected = 1 << 20
				}
				if unit != expected {
					t.Fatalf("resumed block size %d want %d", unit, expected)
				}
			}
			if wire < upgradeSize-saved || wire > upgradeSize-saved+(512<<10) {
				t.Fatalf("resume wire=%d retained=%d", wire, saved)
			}
			if got := sum(t, one(t, dir, "inbox", "*.bin")); got != want {
				t.Fatal("source mismatch")
			}
			files, err := os.ReadDir(filepath.Join(dir, "inbox"))
			require(t, err)
			if len(files) != 1 {
				t.Fatal("stale partials", files)
			}
			t.Logf("retained=%d resumed sender bytes=%d block=%d SHA-256 verified", saved, wire, unit)
		})
	}
	t.Run("queue-receipts", func(t *testing.T) {
		dir, want := profile(t)
		invoke(t, prior, "crash", "queue", dir)
		var index map[string]json.RawMessage
		readJSON(t, filepath.Join(dir, "queue", "queue.json"), &index)
		if _, ok := index["Version"]; ok {
			t.Fatal("expected historical unversioned index")
		}
		exported := one(t, dir, "inbox", "*.bin")
		if sum(t, exported) != want {
			t.Fatal("unconfirmed file mismatch")
		}
		require(t, os.Remove(exported))
		require(t, os.Remove(filepath.Join(dir, "source")))
		// Simulate an unavailable journal, then restore it. No user file or
		// index is forged and the second job has only its private snapshot.
		journal, backup := filepath.Join(dir, "receipts"), filepath.Join(dir, "backup")
		require(t, os.Rename(journal, backup))
		invoke(t, current, "missing", "queue", dir)
		require(t, os.Remove(journal))
		require(t, os.Rename(backup, journal))
		invoke(t, current, "recover", "queue", dir)
		if sum(t, one(t, dir, "inbox", "*.bin")) != want {
			t.Fatal("snapshot mismatch")
		}
		files, err := os.ReadDir(filepath.Join(dir, "queue"))
		require(t, err)
		if len(files) != 1 || files[0].Name() != "queue.json" {
			t.Fatal("snapshot leak", files)
		}
	})
}

func profile(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	f, err := os.Create(src)
	require(t, err)
	_, err = io.CopyN(f, rand.Reader, upgradeSize)
	require(t, err)
	require(t, f.Close())
	return dir, sum(t, src)
}

func readJSON(t *testing.T, path string, target any) {
	t.Helper()
	data, err := os.ReadFile(path)
	require(t, err)
	require(t, json.Unmarshal(data, target))
}

func one(t *testing.T, dir, sub, pattern string) string {
	t.Helper()
	folder := filepath.Join(dir, sub)
	names, err := os.ReadDir(folder)
	require(t, err)
	var path string
	for _, f := range names {
		match, err := filepath.Match(pattern, f.Name())
		require(t, err)
		if match {
			if path != "" {
				t.Fatal("multiple matches", pattern)
			}
			path = filepath.Join(folder, f.Name())
		}
	}
	if path == "" {
		t.Fatal("missing file", pattern, names)
	}
	return path
}

func invoke(t *testing.T, exe, mode, version, dir string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, exe, mode, version, dir).CombinedOutput()
	if mode == "crash" {
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 73 {
			t.Fatalf("missing crash checkpoint: %v %s", err, output)
		}
	} else if err != nil {
		t.Fatalf("%s: %v %s", mode, err, output)
	}
	return string(output)
}
