package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bropines/tailshare"
)

func TestOneShotArguments(t *testing.T) {
	for _, line := range []string{
		"send --peer phone --prehash file path", "send --peer phone text -", "send --peer phone link https://example.org/", "send --peer phone --streams 32 --name input.bin file -",
		"send --peer phone file a b dir", "receive --peer phone --accept --kind batch", "receive --peer phone --accept --kind text --stdout",
		"probe --peer phone", "receive --peer phone --kind file --accept --max-bytes 0",
	} {
		args := strings.Fields(line)
		if _, err := parseCLI(args[0], args[1:]); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	for _, line := range []string{
		"send --peer phone --prehash text x", "send --peer phone --prehash file a b", "send text -", "send --peer phone text a b", "send --peer phone file - path", "send --peer phone --name ../file file -", "send --peer phone --name foo text x", "send --peer phone --streams 33 file a", "send --peer phone --streams 0 file a",
		"receive --peer phone --kind text", "receive --accept --kind text", "receive --accept --peer phone", "receive --peer phone --accept --kind batch --stdout", "receive --peer phone --accept --kind text --max-bytes -1", "receive --peer phone --accept --kind text --timeout 0s",
		"receive --peer phone --accept --kind text --output no", "receive --peer phone --accept --kind file --stdout --output no", "receive --peer phone --accept --kind image --output=", "probe --peer phone --accept", "probe --peer phone extra", "send --peer phone --lan= text hi",
	} {
		args := strings.Fields(line)
		if _, err := parseCLI(args[0], args[1:]); exitCode(err) != 2 {
			t.Errorf("accepted %q", line)
		}
	}
	for err, want := range map[error]int{nil: 0, tailshare.ErrUntrusted: 3, tailshare.ErrRejected: 4, tailshare.ErrExpired: 5, context.DeadlineExceeded: 5, context.Canceled: 130, io.ErrUnexpectedEOF: 1} {
		if code := exitCode(err); code != want {
			t.Errorf("%v: %d", err, code)
		}
	}
}

func TestOneShotTrustBeforeReading(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	_, api := testNetwork(t)
	in := strings.NewReader("private")
	var output bytes.Buffer
	err := oneShot(t.Context(), api, "send", []string{"--peer", "phone", "text", "-"}, in, &output, io.Discard)
	if !errors.Is(err, tailshare.ErrUntrusted) || in.Len() != 7 || output.Len() != 0 {
		t.Fatal(err)
	}
	o := cliOptions{accept: true, id: "phone", kind: "file", maxBytes: 42}
	event := tailshare.Event{Kind: "file", PeerID: "phone", Total: 42}
	if !o.allowed(event) {
		t.Fatal("valid offer")
	}
	for _, bad := range []tailshare.Event{
		{Kind: "file", PeerID: "phone", Total: 43}, {Kind: "file", PeerID: "other"}, {Kind: "batch", PeerID: "phone"},
	} {
		if o.allowed(bad) {
			t.Fatal("unexpected offer", bad)
		}
	}
	o.accept = false
	if o.allowed(event) {
		t.Fatal("consent required")
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestOneShotStorage(t *testing.T) {
	dir := t.TempDir()
	if _, err := stageInput(t.Context(), dir, strings.NewReader("abc"), 2); !errors.Is(err, tailshare.ErrFile) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("stale input")
	}
	b := []byte{0, 255, 1, 13, 10, 128}
	f, err := stageInput(t.Context(), dir, bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	ev := tailshare.Event{Type: "received", Path: f.Name(), Kind: "file", Total: int64(len(b)), Name: "a.bin"}
	if err = emitReceived(brokenWriter{}, ev, true); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if _, err = os.Stat(f.Name()); err != nil {
		t.Fatal("stdout failure deleted file")
	}
	var out bytes.Buffer
	if err = emitReceived(&out, ev, false); err != nil {
		t.Fatal(err)
	}
	var metadata map[string]any
	if json.Unmarshal(out.Bytes(), &metadata) != nil || metadata["path"] != filepath.Clean(f.Name()) || metadata["type"] != "received" {
		t.Fatal("bad metadata")
	}
	out.Reset()
	if err = emitReceived(&out, ev, true); err != nil || !bytes.Equal(b, out.Bytes()) {
		t.Fatal(err)
	}
	if _, err = os.Stat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staged output left behind")
	}
}

func TestStdioReportsFramingErrors(t *testing.T) {
	_, api := testNetwork(t)
	if err := runUI(t.Context(), api, strings.NewReader(strings.Repeat("x", 512<<10)), io.Discard); err == nil {
		t.Fatal("oversized command accepted")
	}
	if err := runUI(t.Context(), api, strings.NewReader(""), brokenWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestHashingOnDiagnosticStream(t *testing.T) {
	var out bytes.Buffer
	report, stop := progressSink(&out)
	report(tailshare.Event{Type: "hashing", Outgoing: true, Total: 101})
	stop()
	var got tailshare.Event
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Type != "hashing" || got.Total != 101 || !got.Outgoing {
		t.Fatal(out.String(), err)
	}
}
