package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClearPartials(t *testing.T) {
	// Simulated writers must use the same canonical inbox keys as the
	// engine, including on macOS where /var resolves to /private/var.
	rawDir := t.TempDir()
	dir, err := filepath.EvalSymlinks(rawDir)
	if err != nil {
		t.Fatal(err)
	}
	path := func(key string) string { return filepath.Join(dir, "."+digest([]byte(key))+".part") }
	idle, live, link := path("idle"), path("live"), path("link")
	keep := []string{live, live + ".writing", filepath.Join(dir, "mine.part"), filepath.Join(dir, "finished.bin")}
	for _, p := range append(keep, idle, idle+".writing", path("orphan")+".writing") {
		if err := os.WriteFile(p, []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writing.Store(live, true)
	defer writing.Delete(live)
	symlink := os.Symlink(keep[3], link) == nil
	if n, err := ClearPartials(rawDir); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	for _, p := range []string{idle, idle + ".writing", path("orphan") + ".writing"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal(p, err)
		}
	}
	if symlink {
		keep = append(keep, link)
	}
	for _, p := range keep {
		if _, err := os.Lstat(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ClearPartials("."); err != ErrFile {
		t.Fatal(err)
	}
}
func TestExplicitDiscard(t *testing.T) {
	_, b := pair(t, 0, -1)
	id, _ := newID()
	o, err := b.proposeMessage("peer", message{ID: id, Kind: "file", Name: "f", MIME: "text/plain", Total: 100, SHA256: digest(nil), Chunks: true})
	if err != nil {
		t.Fatal(err)
	}
	part := b.partPath(o)
	if err = os.WriteFile(part, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = b.Accept(b.next(t, "offer").ID); err != nil {
		t.Fatal(err)
	}
	<-o.session.ready
	if o.session.initErr != nil {
		t.Fatal(o.session.initErr)
	}
	if n, err := ClearPartials(b.cfg.ReceiveDir); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if err := b.CancelAndDiscard(o.localID); err != nil {
		t.Fatal(err)
	}
	b.next(t, "cancelled")
	for _, p := range []string{part, part + ".writing"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal(p, err)
		}
	}
}
