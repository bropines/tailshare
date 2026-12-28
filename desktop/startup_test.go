package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bropines/tailshare"
)

func TestBusyListenerLeavesActiveTransfersIntact(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, root)
	}
	n, api := testNetwork(t)
	dir, err := configDir(n.profile)
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(dir, "inbox")
	batch := filepath.Join(inbox, "."+strings.Repeat("a", 32)+".batch")
	if err := os.MkdirAll(batch, 0700); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(inbox, "."+strings.Repeat("b", 64)+".part")
	files := map[string]string{
		filepath.Join(batch, "file"): "active batch",
		part:                         "active upload",
		part + ".writing":            strings.Repeat("\x00", 8),
	}
	for path, data := range files {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	busy := errors.New("address already in use")
	listen := func(string, string) (net.Listener, error) { return nil, busy }
	s, err := startSession(context.Background(), api, "", listen, func(tailshare.Event) bool { return true }, func(err error) { t.Error(err) })
	if s != nil {
		s.close()
	}
	if !errors.Is(err, busy) {
		t.Fatalf("want bind error, got %v", err)
	}
	for path, want := range files {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("active file %s modified or lost: %q, %v", path, got, err)
		}
	}
}

type startupListener struct {
	net.Listener
	closed bool
}

func (l *startupListener) Close() error {
	l.closed = true
	return nil
}

func TestEngineInitFailureReleasesListener(t *testing.T) {
	n, _ := testNetwork(t)
	l := new(startupListener)
	listen := func(string, string) (net.Listener, error) { return l, nil }
	if _, _, err := listenAndOpen(n, nil, listen, tailshare.Config{}); err == nil || !l.closed {
		t.Fatalf("invalid config: err=%v listener closed=%v", err, l.closed)
	}
}
