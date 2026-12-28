//go:build legacy_gui

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

func runShellDesktop(listener net.Listener, request *shareRequest) error {
	runDesktop(listener, request)
	return nil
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

func (g *desktopWindow) hasSelection() bool { return len(g.selection) > 0 || g.sharedDraft != nil }

func (c *canvas) draftPage(x, w int32) {
	d := c.sharedDraft
	title, cmd := "Текст", "text"
	if d.Kind == "link" {
		title, cmd = "Ссылка", "send"
	}
	icon := "\ue8a5"
	if d.Kind == "link" {
		icon = "\ue71b"
	}
	size := humanSize(int64(len(d.Value)))
	c.selectionCard(x, w, "Из Windows", icon, title+"  ·  "+size, "Будет отправлено всё содержимое поля.", func() {
		s, id := c.session, c.peer
		pin := s.pins.get(id)
		if !c.ask("Подтверждение отправки", fmt.Sprintf("%s • %s\n\nОтправить на %s?", title, size, cleanLabel(id))) || c.closing || c.sharedDraft != d || c.session != s || c.peer != id || s.pins.get(id) != pin {
			return
		}
		if len(c.pending) >= 32 {
			c.note("", errors.New("В очереди может быть до 32 передач"))
			return
		}
		c.clearSelection()
		c.queue(job{cmd: cmd, id: id, value: d.Value})
	})
}
