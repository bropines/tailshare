package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tailscale/go-winio"
)

func TestGUIExplorerPaths(t *testing.T) {
	for _, p := range []string{"", "x", `C:relative`, `C:\`, `C:\..\x`, `C:\x:y`, `\\server\x`, `\\?\C:\x`, `C:\NUL`, `C:\tail.\x`, "C:\\bad\nname", "C:\\x\u202ey", "--peer"} {
		if explorerPaths([]string{p}) == nil {
			t.Errorf("accepted %q", p)
		}
	}
	if explorerPaths(nil) == nil || explorerPaths(slices.Repeat([]string{`C:\foo`}, 33)) == nil {
		t.Fatal("invalid number accepted")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "тест x.mp4")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := localSelection([]string{dir, file}); err != nil {
		t.Fatal(err)
	}
	if localSelection([]string{filepath.Join(dir, "missing")}) == nil {
		t.Fatal("accepted missing path")
	}
	if err := shareExplorer([]string{file}); err == nil {
		t.Fatal("accepted missing separator")
	}
}

func TestGUIExplorerIPC(t *testing.T) {
	name, config, err := shareEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	name += fmt.Sprintf("-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	l, err := winio.ListenPipe(name, config)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if other, err := winio.ListenPipe(name, config); err == nil {
		other.Close()
		t.Fatal("second server")
	}
	paths := []string{`C:\Фото 1.jpg`, `C:\work\notes`}
	for _, accept := range []bool{true, false} {
		staged := make(chan []string, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			handleSelection(t.Context(), c, func(p *shareRequest) bool { staged <- p.Paths; return accept })
		}()
		err = forwardSelection(name, &shareRequest{Paths: paths})
		if (err == nil) != accept {
			t.Fatalf("accept=%v: %v", accept, err)
		}
		select {
		case got := <-staged:
			if !slices.Equal(got, paths) {
				t.Fatal(got)
			}
		case <-time.After(time.Second):
			t.Fatal("no preview")
		}
	}
}

// Exercise both executable identity checks with distinct PIDs. The test only
// sends synthetic paths to the unique test endpoint and never launches a GUI.
func TestGUIExplorerSecondProcess(t *testing.T) {
	name, config, err := shareEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{`C:\work\archive`, `C:\work\résumé.txt`}
	if parent := os.Getenv("TAILSHARE_TEST_SHARE_PID"); parent != "" {
		if err := forwardSelection(name+"-subtest-"+parent, &shareRequest{Paths: paths}); err != nil {
			t.Fatal(err)
		}
		return
	}
	pid := fmt.Sprint(os.Getpid())
	l, err := winio.ListenPipe(name+"-subtest-"+pid, config)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			handleSelection(t.Context(), c, func(p *shareRequest) bool { return slices.Equal(p.Paths, paths) })
		}
	}()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestGUIExplorerSecondProcess$")
	cmd.Env = append(os.Environ(), "TAILSHARE_TEST_SHARE_PID="+pid)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second process: %v %s", err, output)
	}
}

func TestExplorerIndependentSelections(t *testing.T) {
	g := desktopWindow{selection: []string{"C:\\first.txt"}, peer: "pinned"}
	if g.stageSelection(&shareRequest{Paths: []string{"C:\\second.txt"}}) || !slices.Equal(g.selection, []string{"C:\\first.txt"}) || g.peer != "pinned" {
		t.Fatal("unrelated selections mixed")
	}
}
