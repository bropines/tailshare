package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

var errSharePath = errors.New("Выберите от 1 до 32 локальных файлов или папок без ссылок и сетевых путей")
var errShareBusy = errors.New("Не удалось передать выбор в окно TailShare. Закройте диалог или завершите предыдущий выбор и повторите")

func explorerPaths(paths []string) error {
	if len(paths) == 0 || len(paths) > 32 {
		return errSharePath
	}
	total := 0
	for _, p := range paths {
		total += len(p)
		if total > 96<<10 || len(p) < 4 || p[1:3] != `:\` || !(p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') {
			return errSharePath
		}
		for _, s := range strings.Split(p[3:], `\`) {
			if !portablePart(s) {
				return errSharePath
			}
		}
	}
	return nil
}

// Check attributes only after explicit confirmation and before gathering.
// Reject mapped drives and reparse points, including parent junctions.
func localSelection(paths []string) error {
	if err := explorerPaths(paths); err != nil {
		return err
	}
	for _, p := range paths {
		switch windows.GetDriveType(wide(p[:3])) {
		case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_CDROM, windows.DRIVE_RAMDISK:
		default:
			return errSharePath
		}
		path := p[:3]
		for _, name := range strings.Split(p[3:], `\`) {
			path = filepath.Join(path, name)
			attr, err := windows.GetFileAttributes(wide(path))
			if err != nil || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
				return errSharePath
			}
		}
	}
	return nil
}

func shareEndpoint() (string, *winio.PipeConfig, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		return "", nil, err
	}
	sid := u.User.Sid.String()
	return fmt.Sprintf(`\\.\pipe\TailShare-Explorer-v1-%s-%d`, sid, session), &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")"}, nil
}

// Check both pipe endpoints. Do not send filenames to a squatted pipe or
// accept requests from a different program, account or elevated instance.
func sharePeer(c net.Conn, server bool) bool {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	getPID := windows.GetNamedPipeClientProcessId
	if server {
		getPID = windows.GetNamedPipeServerProcessId
	}
	var pid uint32
	if getPID(windows.Handle(f.Fd()), &pid) != nil {
		return false
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(proc)
	var token windows.Token
	if windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	self := windows.GetCurrentProcessToken()
	a, e1 := self.GetTokenUser()
	b, e2 := token.GetTokenUser()
	if e1 != nil || e2 != nil || !a.User.Sid.Equals(b.User.Sid) || self.IsElevated() != token.IsElevated() {
		return false
	}
	path := make([]uint16, 32768)
	n := uint32(len(path))
	exe, err := os.Executable()
	return err == nil && windows.QueryFullProcessImageName(proc, 0, &path[0], &n) == nil && strings.EqualFold(exe, windows.UTF16ToString(path[:n]))
}

func forwardSelection(name string, request *shareRequest) error {
	timeout := 5 * time.Second
	c, err := winio.DialPipe(name, &timeout)
	if err != nil {
		return errShareBusy
	}
	defer c.Close()
	if !sharePeer(c, true) || c.SetDeadline(time.Now().Add(timeout)) != nil {
		return errShareBusy
	}
	if err = json.NewEncoder(c).Encode(request); err != nil {
		return errShareBusy
	}
	var ok bool
	if json.NewDecoder(io.LimitReader(c, 16)).Decode(&ok) != nil || !ok {
		return errShareBusy
	}
	return nil
}

func handleSelection(ctx context.Context, c net.Conn, stage func(*shareRequest) bool) {
	defer c.Close()
	if !sharePeer(c, false) || c.SetDeadline(time.Now().Add(5*time.Second)) != nil {
		return
	}
	var request *shareRequest
	decoder := json.NewDecoder(io.LimitReader(c, 640<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || !request.valid() || ctx.Err() != nil {
		return
	}
	_ = json.NewEncoder(c).Encode(stage(request))
}

func (g *desktopWindow) serveSelections(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		// Keep a margin before the forwarding process gives up at five seconds.
		ctx, cancel := context.WithTimeout(g.ctx, 4*time.Second)
		handleSelection(ctx, c, func(request *shareRequest) bool {
			done := make(chan bool, 1)
			if !g.post(func() { done <- ctx.Err() == nil && g.stageSelection(request) }) {
				return false
			}
			select {
			case ok := <-done:
				return ok
			case <-ctx.Done():
				return false
			}
		})
		cancel()
	}
}

func (g *desktopWindow) stageSelection(request *shareRequest) bool {
	if g.modal || g.closing {
		return false
	}
	if request != nil {
		if g.hasSelection() || !request.valid() {
			return false
		}
		g.selection, g.sharedDraft = request.Paths, request.Draft
		g.peer = ""
		preview := strings.Join(request.Paths, "\r\n")
		if request.Draft != nil {
			preview = strings.ReplaceAll(strings.ReplaceAll(request.Draft.Value, "\r\n", "\n"), "\n", "\r\n")
		}
		putText(g.preview, preview)
		if g.session != nil {
			g.nav(pageSend)
		} else {
			g.nav(pageNetwork)
		}
	}
	g.reveal()
	return true
}

func (g *desktopWindow) clearSelection() {
	g.selection = nil
	g.sharedDraft = nil
	putText(g.preview, "")
	g.nav(pageSend)
}

func (c *canvas) selectionPage(x, w int32) {
	c.selectionCard(x, w, "Из Проводника", "\ue8b7", fmt.Sprintf("Выбрано объектов  ·  %d", len(c.selection)), "В папках будут переданы все файлы, в том числе скрытые.", func() {
		// Keep the preview on screen if the user declines confirmation.
		if c.queuePaths(c.selection, false, true) {
			c.clearSelection()
		}
	})
}

func (c *canvas) selectionCard(x, w int32, source, icon, caption, hint string, confirm func()) {
	subtitle := "Выберите доверенное устройство слева."
	s, id := c.session, c.peer
	pin := ""
	if s != nil && id != "" {
		pin = s.pins.get(id)
	}
	if pin != "" {
		subtitle = "Получатель  ·  " + cleanLabel(id)
	}
	c.heading(x, w, source, subtitle)
	y := int32(170)
	h := c.height - y - 87
	c.box(x, y, w, h, 16, white)
	c.symbol(x+17, y+11, 28, 40, 19, sea, icon)
	c.bold(x+54, y+11, w-74, 40, 16, ink, caption)
	c.field(c.preview, x+18, y+58, w-36, h-169)
	c.symbol(x+18, y+h-103, 19, 32, 15, muted, "\ue946")
	c.label(x+45, y+h-103, w-63, 32, 14, muted, hint)
	c.button(x+18, y+h-55, 112, 38, "clearSelection", "", "Отменить", white, ink, c.clearSelection)
	if pin != "" {
		c.button(x+w-238, y+h-55, 220, 38, "confirmSelection", "\ue724", "Проверить и отправить", sea, white, func() {
			if c.closing || c.session != s || c.peer != id || s.pins.get(id) != pin {
				return
			}
			if len(c.pending) >= 32 {
				c.note("", errors.New("В очереди может быть до 32 передач"))
				return
			}
			confirm()
		})
	}
}

func launchWindows(request *shareRequest) error {
	name, config, err := shareEndpoint()
	if err != nil {
		return err
	}
	listener, err := winio.ListenPipe(name, config)
	if err != nil {
		err = forwardSelection(name, request)
		if err == nil && request != nil {
			signalStaged()
		}
		return err
	}
	defer listener.Close()
	runDesktop(listener, request)
	return nil
}

func shareExplorer(args []string) error {
	if len(args) < 2 || args[0] != "--" || explorerPaths(args[1:]) != nil {
		return errSharePath
	}
	return launchWindows(&shareRequest{Paths: args[1:]})
}
