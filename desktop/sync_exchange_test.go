package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

func TestSyncExchange(t *testing.T) {
	oldRoot := storageRoot
	storageRoot = t.TempDir()
	defer func() { storageRoot = oldRoot }()
	var dirs [2]string
	var jobs [2]job
	var certs [2]tls.Certificate
	for i := range jobs {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		jobs[i], err = makeFolderJob("peer", root)
		if err != nil {
			t.Fatal(err)
		}
		dirs[i], err = configDir(fmt.Sprintf("sync-%x", sha256.Sum256([]byte(root))))
		if err != nil {
			t.Fatal(err)
		}
		certs[i], err = tailshare.LoadIdentity(filepath.Join(dirs[i], "cert"))
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(del bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var ln [2]net.Listener
		for i := range ln {
			var err error
			ln[i], err = net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln[i].Close()
		}
		var diag [2]bytes.Buffer
		done := make(chan error, 2)
		for i, j := range jobs {
			tmp, err := os.MkdirTemp(dirs[i], "rcv")
			if err != nil {
				t.Fatal(err)
			}
			cfg := tailshare.Config{Certificate: certs[i], ReceiveDir: tmp, Pin: func(string) string { return tailshare.Fingerprint(certs[1-i]) }, Identify: func(context.Context, net.Conn) (string, error) { return "peer", nil }, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp4", ln[1-i].Addr().String())
			}}
			go func() {
				done <- exchangeSync(ctx, cfg, func(c tailshare.Config) (net.Listener, *tailshare.Engine, error) {
					e, err := tailshare.New(c)
					return ln[i], e, err
				}, j, dirs[i], filepath.Join(dirs[i], "base"), "docs", i == 0, del, 1<<20, io.Discard, &diag[i])
			}()
		}
		for range jobs {
			if err := <-done; err != nil {
				t.Error(err)
				cancel()
			}
		}
		if !strings.Contains(diag[0].String(), "listening") || diag[1].Len() != 0 {
			t.Error("wrong listening notification")
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	path := func(i int, name string) string { return filepath.Join(jobs[i].value, name) }
	write := func(i int, name, s string) {
		t.Helper()
		if err := os.WriteFile(path(i, name), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(i int, name, s string) {
		t.Helper()
		data, err := os.ReadFile(path(i, name))
		if err != nil || string(data) != s {
			t.Fatalf("%d %s got %q want %q err %v", i, name, data, s, err)
		}
	}
	write(0, "a", "first")
	write(1, "b", "second")
	write(0, "empty", "")
	run(false)
	check(1, "a", "first")
	check(0, "b", "second")
	check(1, "empty", "")
	write(1, "a", "changed")
	run(false)
	check(0, "a", "changed")
	write(0, "b", "left")
	write(1, "b", "right")
	run(false)
	for i := range jobs {
		copies, err := filepath.Glob(path(i, "b.conflict-*"))
		if err != nil || len(copies) != 1 {
			t.Fatal(copies, err)
		}
		a, _ := os.ReadFile(copies[0])
		b, _ := os.ReadFile(path(i, "b"))
		if string(a)+string(b) != "leftright" && string(a)+string(b) != "rightleft" {
			t.Fatal(string(a), string(b))
		}
	}
	if err := os.Remove(path(1, "a")); err != nil {
		t.Fatal(err)
	}
	run(false)
	check(1, "a", "changed")
	if err := os.Remove(path(1, "a")); err != nil {
		t.Fatal(err)
	}
	run(true)
	if _, err := os.Stat(path(0, "a")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var history bytes.Buffer
	if err := syncCommand(t.Context(), nil, []string{"history", jobs[0].value}, &history, io.Discard); err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{}
	dec := json.NewDecoder(&history)
	for dec.More() {
		var v syncVersion
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		if v.Name == "a" {
			versions[v.Kind] = v.ID
		}
	}
	for _, kind := range []string{"trash", "version"} {
		if err := syncCommand(t.Context(), nil, []string{"restore", "--version", versions[kind], jobs[0].value}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		if kind == "trash" {
			check(0, "a", "changed")
		} else {
			check(0, "a", "first")
		}
	}
}

func TestSyncValidation(t *testing.T) {
	f := syncFile{strings.Repeat("a", 64), 1}
	for _, tree := range []syncTree{{"../x": f}, {"a": f, "a/x": f}, {"A/b": f, "a/d": f}, {"/x": f}, {".tailshare-sync-x": f}, {"CON": f}} {
		if tree.validate() == nil {
			t.Fatal(tree)
		}
	}
	base := syncTree{"a": f}
	a := syncManifest{Share: "share", Base: base.digest(), Delete: true, Files: base}
	b := syncManifest{Share: "share", Base: base.digest(), Files: syncTree{}}
	for range 2 {
		p, err := mergeSync(a, b, base)
		if err != nil || p.Result["a"] != f {
			t.Fatal(p, err)
		}
		b.Delete = true
		b.Base = "different"
	}
}

func TestSyncFailedApply(t *testing.T) {
	dir := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j, err := makeFolderJob("peer", root)
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(dir, "blob")
	target := filepath.Join(root, "file")
	write := func(path, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	hash := func(s string) syncFile { return syncFile{fmt.Sprintf("%x", sha256.Sum256([]byte(s))), int64(len(s))} }
	write(target, "edit")
	write(blob, "bad")
	next := syncTree{"file": hash("new")}
	old := syncTree{"file": hash("old")}
	blobs := map[string]string{hash("new").SHA: blob}
	run := func() {
		t.Helper()
		if applySync(t.Context(), j, dir, old, next, blobs, 3) == nil {
			t.Fatal("unsafe update allowed")
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "edit" {
			t.Fatal(string(data), err)
		}
	}
	run()
	write(blob, "new")
	run()
	old = syncTree{}
	run()
	if syncFits(old, syncTree{"a": hash("new"), "b": hash("new")}, 5) {
		t.Fatal("duplicate exceeded expanded limit")
	}
}

func TestSyncConflictSurvivesSiblingDeletion(t *testing.T) {
	x := syncFile{strings.Repeat("a", 64), 1}
	y := syncFile{strings.Repeat("b", 64), 1}
	sibling := "f.conflict-" + y.SHA[:12]
	base := syncTree{sibling: y}
	a := syncManifest{Share: "s", Base: base.digest(), Delete: true, Files: syncTree{"f": x}}
	b := syncManifest{Share: "s", Base: base.digest(), Delete: true, Files: syncTree{"f": y, sibling: y}}
	for range 2 {
		p, err := mergeSync(a, b, base)
		if err != nil || p.Result["f"] != x || p.Result[sibling] != y {
			t.Fatal(p, err)
		}
		a, b = b, a
	}
}

func TestSyncSendUsesManifestContents(t *testing.T) {
	src := t.TempDir()
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, "f"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("old")))
	stage := func() ([]tailshare.Item, error) {
		return stageSyncSend(t.Context(), root, t.TempDir(), syncTree{"f": {hash, 3}}, map[string]string{hash: "f"})
	}
	write("new")
	if _, err := stage(); err == nil {
		t.Fatal("sent changed file")
	}
	write("old")
	items, err := stage()
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	write("new")
	if data, err := os.ReadFile(items[0].Path); err != nil || string(data) != "old" {
		t.Fatal(string(data), err)
	}
}
