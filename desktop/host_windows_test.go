//go:build !legacy_gui

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
)

func TestUICompanionLocation(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "tailshare.exe")
	ui := filepath.Join(dir, "tailshare-ui.exe")
	if err := os.WriteFile(exe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := adjacentUI(exe); !errors.Is(err, errMissingUI) {
		t.Fatal(err)
	}
	if err := os.Link(exe, ui); err == nil {
		if _, err := adjacentUI(exe); !errors.Is(err, errMissingUI) {
			t.Fatal("recursion guard")
		}
		if err := os.Remove(ui); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(ui, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if path, err := adjacentUI(exe); err != nil || path != ui {
		t.Fatal(path, err)
	}
}

func TestPreviewCancelAndRefusal(t *testing.T) {
	ch := make(chan shellPreview)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan bool, 1)
	go func() { done <- showPreview(ctx, ch, nil) }()
	cancel()
	if <-done {
		t.Fatal("cancelled handoff acknowledged")
	}
	go func() { done <- showPreview(t.Context(), ch, nil) }()
	req := <-ch
	if req.msg["type"] != "shell" || req.msg["kind"] != "" || req.msg["value"] != "" {
		t.Fatal("invalid reveal")
	}
	req.ack <- false
	if <-done {
		t.Fatal("refusal not propagated")
	}
}

// Exercise actual Windows stdin/stdout pipes and the same hosted Go engine as
// the production launcher. No real network profile or GUI is opened.
func TestRustHost(t *testing.T) {
	if mode := os.Getenv("TAILSHARE_TEST_UI"); mode != "" {
		if mode == "blocked" {
			time.Sleep(20 * time.Second)
			os.Exit(9)
		}
		in := bufio.NewScanner(os.Stdin)
		in.Buffer(nil, 1<<20)
		count := 0
		for in.Scan() {
			var m struct {
				Type, Kind, Value, ID string
				Paths                 []string
			}
			if json.Unmarshal(in.Bytes(), &m) != nil {
				os.Exit(2)
			}
			if m.Type == "interfaces" {
				continue
			}
			if m.Type != "shell" || m.ID == "" {
				os.Exit(3)
			}
			count++
			switch count {
			case 1:
				if m.Kind != "text" || m.Value != strings.Repeat("<", 65536) || len(m.Paths) != 0 {
					os.Exit(4)
				}
			case 2:
				if m.Kind != "" || m.Value != "" || len(m.Paths) != 0 {
					os.Exit(5)
				}
			case 3:
				if len(m.Paths) != 1 || m.Paths[0] != "C:\\work\\test.txt" {
					os.Exit(6)
				}
			}
			_ = json.NewEncoder(os.Stdout).Encode(uiMsg{"cmd": "previewed", "id": m.ID, "accepted": mode != "deny"})
			if count == 3 {
				fmt.Println(`{"cmd":"quit"}`)
				// The Go runtime should not kill us immediately after a graceful quit.
				time.Sleep(100 * time.Millisecond)
				os.Exit(0)
			}
		}
		os.Exit(7)
	}
	for _, mode := range []string{"accept", "deny", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			name, cfg, err := shareEndpoint()
			if err != nil {
				t.Fatal(err)
			}
			name += fmt.Sprintf("-ui-%d-%d", os.Getpid(), time.Now().UnixNano())
			l, err := winio.ListenPipe(name, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe, "-test.run=^TestRustHost$")
			cmd.Env = append(os.Environ(), "TAILSHARE_TEST_UI="+mode)
			req := &shareRequest{Draft: &sharedDraft{Kind: "text", Value: strings.Repeat("<", 65536)}}
			staged := make(chan struct{})
			done := make(chan error, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			go func() { done <- hostDesktop(ctx, cmd, l, req, func() { close(staged) }) }()
			if mode == "blocked" {
				time.Sleep(250 * time.Millisecond)
				cancel()
			}
			select {
			case <-staged:
				if mode != "accept" {
					t.Fatal("unexpected success")
				}
				if err = forwardSelection(name, nil); err != nil {
					t.Fatal(err)
				}
				if err = forwardSelection(name, &shareRequest{Paths: []string{"C:\\work\\test.txt"}}); err != nil {
					t.Fatal(err)
				}
				if err = <-done; err != nil {
					t.Fatal(err)
				}
			case err = <-done:
				if !(mode == "blocked" && errors.Is(err, context.Canceled) || mode == "deny" && errors.Is(err, errShareBusy)) {
					t.Fatal("unexpected startup result", err)
				}
			case <-time.After(7 * time.Second):
				t.Fatal("host hung after cancellation")
			}
		})
	}
}
