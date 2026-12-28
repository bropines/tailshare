package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bropines/tailshare"
)

func TestInspectProfile(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	n, api := testNetwork(t)
	qr := filepath.Join(dir, "pair.png")
	var out bytes.Buffer
	if err := inspectProfile(t.Context(), api, "whoami", []string{"--qr", qr}, &out); err != nil {
		t.Fatal(err)
	}
	var who map[string]string
	if err := json.Unmarshal(out.Bytes(), &who); err != nil || who["id"] != "self" || !validPin(who["fp"]) || len(who) != 3 {
		t.Fatal(out.String())
	}
	if err := inspectProfile(t.Context(), api, "whoami", []string{"--qr", qr}, &out); !os.IsExist(err) {
		t.Fatal(err)
	}
	code, err := readPairingImage(qr)
	if err != nil {
		t.Fatal(err)
	}
	id, fp, ip, err := parsePairing(code)
	if err != nil || id != "self" || fp != who["fp"] || ip != "" {
		t.Fatal(code)
	}
	profile, err := configDir(n.profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, pinned := range []bool{false, true} {
		if pinned {
			pins, err := openPins(profile)
			if err != nil {
				t.Fatal(err)
			}
			if err := pins.update("phone", strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
		}
		out.Reset()
		if err := inspectProfile(t.Context(), api, "peers", nil, &out); err != nil {
			t.Fatal(err)
		}
		var msg struct{ Peers []peerRow }
		if err := json.Unmarshal(out.Bytes(), &msg); err != nil || len(msg.Peers) != 1 || msg.Peers[0].ID != "phone" || msg.Peers[0].Pinned != pinned || strings.Contains(out.String(), "\x1b") {
			t.Fatal(out.String())
		}
	}
	for _, args := range [][]string{{"--lan="}, {"--qr", "ignored"}, {"extra"}} {
		if err := inspectProfile(t.Context(), api, "peers", args, &out); err != errUsage {
			t.Fatal(args, err)
		}
	}
}

func TestProgressHasNoPayload(t *testing.T) {
	var buf bytes.Buffer
	report, end := progressSink(&buf)
	for i := range 501 {
		report(tailshare.Event{Type: "progress", Done: int64(i), Total: 500, Text: "secret", Path: "secret", Name: "secret"})
	}
	end()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var row map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &row); err != nil || row["done"] != float64(500) || strings.Contains(buf.String(), "secret") {
		t.Fatal(buf.String())
	}
}

func TestUnreadProgressPipe(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	report, end := progressSink(w)
	report(tailshare.Event{Type: "progress", Done: 1, Total: 1})
	completed := make(chan struct{})
	go func() { end(); close(completed) }()
	select {
	case <-completed:
	case <-time.After(4 * time.Second):
		t.Fatal("unread progress pipe blocked exit")
	}
}

func TestConsoleStreams(t *testing.T) {
	c := console{out: io.Discard, dir: t.TempDir()}
	for _, line := range []string{"settings 17179869184 0 8", "settings 1073741824 0"} {
		if _, err := c.command(t.Context(), strings.Fields(line)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.command(t.Context(), strings.Fields("settings 17179869184 0 33")); err == nil {
		t.Fatal("accepted invalid cap")
	}
	prefs, err := loadSettings(c.dir)
	if err != nil || prefs.Streams != 8 || prefs.Quota != 1<<30 {
		t.Fatal(prefs, err)
	}
}
