//go:build !legacy_gui

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
	"tailscale.com/client/local"
)

var errMissingUI = errors.New("Не найден интерфейс TailShare. Распакуйте клиент целиком в локальную папку. Файлы tailshare.exe и tailshare-ui.exe должны лежать рядом")
var errFailedUI = errors.New("Не удалось запустить интерфейс TailShare. Проверьте, что оба EXE из одной сборки и подходят для этой версии Windows")

func init() {
	if !windowsRussian() {
		errMissingUI = errors.New("TailShare could not find its interface. Extract both tailshare.exe and tailshare-ui.exe to the same local folder.")
		errFailedUI = errors.New("TailShare could not start its interface. Check that both EXE files are from the same build and support this version of Windows.")
	}
	launchShare = shareExplorer
	launchDesktop = func() {
		if storageErr != nil {
			win.MessageBox(0, wide("TailShare portable — Data / Ошибка папки данных\n"+storageErr.Error()), wide("TailShare"), win.MB_OK|win.MB_ICONERROR)
			return
		}
		if err := launchWindows(nil); err != nil {
			win.MessageBox(0, wide(err.Error()), wide("TailShare"), win.MB_OK|win.MB_ICONERROR)
		}
	}
}

// Only run the companion installed with this executable. No PATH search,
// working-directory fallback, network locations or reparse points.
func adjacentUI(exe string) (string, error) {
	path := filepath.Join(filepath.Dir(exe), "tailshare-ui.exe")
	if localSelection([]string{path}) != nil {
		return "", errMissingUI
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", errMissingUI
	}
	if host, err := os.Stat(exe); err != nil || os.SameFile(st, host) {
		return "", errMissingUI
	}
	return path, nil
}

func runShellDesktop(listener net.Listener, request *shareRequest) error {
	exe, err := os.Executable()
	if err != nil {
		return errMissingUI
	}
	path, err := adjacentUI(exe)
	if err != nil {
		return err
	}
	// Detach only our own console. Named stdout pipes remain available to the
	// Share Target for the staged receipt.
	windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole").Call()
	cmd := exec.Command(path, "--host-stdio")
	cmd.Dir = filepath.Dir(path)
	if trayLaunch() || (request != nil && validPin(request.Target)) {
		cmd.Args = append(cmd.Args, "--tray")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	return hostDesktop(context.Background(), cmd, listener, request, signalStaged)
}

func showPreview(ctx context.Context, previews chan<- shellPreview, r *shareRequest) bool {
	if ctx.Err() != nil || !r.valid() {
		return false
	}
	msg := uiMsg{"type": "shell", "paths": []string{}, "kind": "", "value": ""}
	if r != nil {
		if r.Draft != nil {
			msg["kind"], msg["value"] = r.Draft.Kind, r.Draft.Value
		} else {
			msg["paths"] = r.Paths
			msg["target"] = r.Target
		}
	}
	p := shellPreview{ctx: ctx, msg: msg, ack: make(chan bool, 1)}
	select {
	case previews <- p:
	case <-ctx.Done():
		return false
	}
	select {
	case ok := <-p.ack:
		return ok
	case <-ctx.Done():
		// A quit may follow previewed in the same pipe read.
		select {
		case ok := <-p.ack:
			return ok
		default:
			return false
		}
	}
}

func forwardPreviews(ctx context.Context, listener net.Listener, previews chan<- shellPreview) {
	for ctx.Err() == nil {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		// Leave time for the five-second IPC client to receive the receipt.
		deadline, cancel := context.WithTimeout(ctx, 4*time.Second)
		// handleSelection bounds pipe I/O independently. Cancellation must
		// not close the pipe between a positive UI receipt and the reply.
		handleSelection(deadline, c, func(request *shareRequest) bool { return showPreview(deadline, previews, request) })
		cancel()
	}
}

// The tray GUI and the backend share a lifetime. Pipe endpoints go directly
// to the child, never through an intermediary shell or a public listener.
func hostDesktop(parent context.Context, cmd *exec.Cmd, listener net.Listener, request *shareRequest, staged func()) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	events, err := cmd.StdinPipe()
	if err != nil {
		return errFailedUI
	}
	defer events.Close()
	commands, err := cmd.StdoutPipe()
	if err != nil {
		return errFailedUI
	}
	defer commands.Close()
	if err = cmd.Start(); err != nil {
		return errFailedUI
	}
	kill := func() { _ = cmd.Process.Kill() }
	stop := context.AfterFunc(parent, kill)
	defer stop()

	previews := make(chan shellPreview)
	backend := make(chan error, 1)
	go func() {
		backend <- serveHostedUI(ctx, &local.Client{}, commands, events, net.Listen, previews)
		cancel()
	}()
	var rejected bool
	if request != nil {
		// The first window needs time to initialize graphics. Stay within the
		// Share Target's 12 s budget, even if the child never reads stdin.
		first, done := context.WithTimeout(ctx, 9*time.Second)
		accepted := showPreview(first, previews, request)
		done()
		if accepted {
			staged()
		} else {
			rejected = true
			cancel()
			kill()
		}
	}
	go forwardPreviews(ctx, listener, previews)
	backendErr := <-backend
	// StdoutPipe belongs to the scanner until it reaches EOF or the backend
	// has stopped. Killing a wedged companion must also unblock a pending write.
	_ = listener.Close()
	_ = events.Close()
	// A normal quit lets Rust release its tray resources and exit cleanly.
	watchdog := time.AfterFunc(2*time.Second, kill)
	waitErr := cmd.Wait()
	watchdog.Stop()
	if parent.Err() != nil {
		return parent.Err()
	}
	if rejected {
		return errShareBusy
	}
	if backendErr != nil || waitErr != nil {
		return errFailedUI
	}
	return nil
}
