//go:build legacy_gui

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
	"github.com/lxn/win"
	"tailscale.com/client/local"
)

func (g *desktopWindow) connect(ip string) {
	if g.switching || g.closing {
		return
	}
	if (len(g.running) > 0 || len(g.inbox.waiting) > 0) && !g.ask("Переключить сеть?", "Все передачи и очередь будут остановлены.") {
		return
	}
	g.reconnect(ip)
}

func (g *desktopWindow) reconnect(ip string) {
	clear(g.actions)
	g.actions = nil
	g.generation++
	generation := g.generation
	if g.session != nil {
		g.session.close()
	}
	g.switching, g.refreshing = true, false
	g.session = nil
	g.peers = nil
	g.peer = ""
	g.cancelAll()
	g.running = nil

	g.current = 0
	g.inbox = guiInbox{}
	g.inIndex, g.peerOffset = 0, 0
	g.qr = nil
	for _, e := range []win.HWND{g.addr, g.key, g.edit} {
		putText(e, "")
	}
	g.note("Подключаемся…", nil)
	g.worker(func() {
		ips := lan.Addresses()
		s, err := startSession(g.ctx, &local.Client{}, ip, net.Listen, func(ev tailshare.Event) bool {
			if ev.Type == "progress" && len(g.callbacks) > 32 {
				return true
			}
			return g.post(func() {
				if generation == g.generation && g.session != nil {
					g.event(ev)
				}
			})
		}, func(err error) {
			g.post(func() {
				if generation == g.generation {
					if g.session != nil {
						g.session.close()
						g.cancelAll()
						g.running = nil
						g.session = nil
					}
					g.note("", err)
					g.nav(pageNetwork)
				}
			})
		})
		if !g.post(func() {
			if generation != g.generation {
				if s != nil {
					s.close()
				}
				return
			}
			g.switching = false
			g.lanIPs = ips
			if err != nil {
				g.nav(pageNetwork)
				g.note("", err)
				return
			}
			g.session = s
			if s.local != nil {
				g.worker(func() {
					if err := s.local.Respond(s.ctx, "TailShare", s.fp); err != nil {
						g.post(func() {
							if g.session == s {
								g.note("", fmt.Errorf("Обнаружение LAN недоступно, введите IP вручную • %w", err))
							}
						})
					}
				})
			}
			g.note("Подключено", nil)
			g.nav(pageSend)
			g.refresh()
		}) && s != nil {
			s.close()
		}
	})
}

func (g *desktopWindow) refresh() {
	s := g.session
	if g.refreshing || g.switching {
		return
	}
	g.refreshing = true
	g.invalidate()
	g.worker(func() {
		ips := lan.Addresses()
		var peers []guiPeer
		var err error
		if s != nil {
			peers, err = s.peers()
		}
		g.post(func() {
			if s != g.session {
				return
			}
			g.refreshing = false
			g.lanIPs = ips
			if err != nil {
				g.note("", err)
				return
			}
			g.peers = peers
			g.peerOffset = 0
			g.invalidate()
		})
	})
}
func (g *desktopWindow) selectPeer(id string) {
	g.peer = id
	putText(g.addr, id)
	putText(g.key, formatKey(g.session.pins.get(id)))
	if g.session.pins.get(id) == "" {
		g.nav(pagePair)
	} else {
		g.nav(pageSend)
	}
}
func (g *desktopWindow) checkPair(raw string) {
	id, fp, ip, err := parsePairing(strings.TrimSpace(raw))
	if err == nil && (ip == "") != (g.session.local == nil) {
		err = errors.New("Код относится к другой сети. Сначала переключите сеть.")
	}
	if err != nil {
		g.note("", err)
		return
	}
	putText(g.addr, id)
	putText(g.key, formatKey(fp))
	g.note("Сверьте отпечаток с экраном второго устройства", nil)
}
func (g *desktopWindow) pin() {
	s := g.session
	if s == nil {
		return
	}
	id := strings.TrimSpace(editText(g.addr))
	fp := strings.TrimSpace(editText(g.key))
	if strings.HasPrefix(fp, "tailshare://") {
		g.checkPair(fp)
		return
	}
	if len(fp) == 66 && fp[32:34] == "\r\n" {
		fp = fp[:32] + fp[34:]
	}
	fp = strings.ToLower(fp)
	if s.local != nil && !strings.HasPrefix(id, "lan:") {
		id = "lan:" + id
	}
	if id == "" || id == s.id || !validPin(fp) || fp == s.fp {
		g.note("", errors.New("Введите ID другого устройства и его отпечаток SHA-256"))
		return
	}
	if !g.ask("Доверять устройству?", fmt.Sprintf("Сверьте ID и все 64 символа отпечатка на другом устройстве.\n\n%s\n%s\n%s\n\nДоверять этому ключу?", cleanLabel(id), fp[:32], fp[32:])) {
		return
	}
	g.worker(func() {
		err := s.validate(id)
		g.post(func() {
			if g.session != s || s.ctx.Err() != nil {
				return
			}
			if err == nil {
				err = s.pins.update(id, fp)
			}
			if err != nil {
				g.note("", err)
				return
			}
			g.selectPeer(id)
			g.note("Доверие сохранено. Завершите сопряжение на другом устройстве.", nil)
			g.refresh()
		})
	})
}
func (g *desktopWindow) revoke() {
	s, id := g.session, g.peer
	if s == nil {
		return
	}
	if !g.ask("Отозвать доверие?", fmt.Sprintf("Удалить ключ %s? Все активные передачи и очередь будут остановлены.", cleanLabel(id))) {
		return
	}
	if err := s.pins.update(id, ""); err != nil {
		g.note("", err)
		return
	}
	// Stop before reconnecting. Never leave established sessions using a revoked key.
	s.close()
	g.cancelAll()
	g.running = nil
	g.inbox.waiting = nil
	g.connect(s.ip)
}
func (g *desktopWindow) event(e tailshare.Event) {
	if e.Outgoing {
		if e.Type == "progress" {
			if a := g.get(e.Tag); a != nil {
				a.progress = e
			}
			g.invalidate()
		}
		return
	}
	g.inbox.update(e)
	switch e.Type {
	case "offer":
		g.inIndex = len(g.inbox.waiting) - 1
		g.balloon("Входящая передача. Подтвердите или отклоните её в приложении.")
		g.note("Новая заявка во входящих", nil)

	case "received":
		g.balloon("Передача завершена")
		g.note("Получено • "+cleanLabel(e.PeerID), nil)
		g.inIndex = len(g.inbox.waiting)
	case "failed":
		g.note("", errors.New("Не удалось принять передачу. Проверьте квоту и место на диске."))
	case "expired", "cancelled":
		g.note("Передача отменена или истекло время ожидания", nil)
	}
	g.invalidate()
}
func (g *desktopWindow) decide(e tailshare.Event, accept bool) {
	s := g.session
	if !accept {
		err := s.engine.Reject(e.ID)
		e.Type = "rejected"
		g.inbox.update(e)
		g.note("Отклонено", err)
		return
	}
	e.Type = "accepted"
	g.inbox.update(e)
	g.invalidate()
	g.worker(func() {
		err := s.validate(e.PeerID)
		if err == nil {
			err = s.engine.Accept(e.ID)
		}
		if err != nil {
			s.engine.Reject(e.ID)
			g.post(func() {
				if s != g.session {
					return
				}
				e.Type = "cancelled"
				g.inbox.update(e)
				g.note("", err)
			})
		}
	})
}

func (g *desktopWindow) queue(j job) {
	s := g.session
	if len(g.pending) >= 32 {
		j.cleanup()
		g.note("", errors.New("В очереди может быть до 32 передач"))
		return
	}
	if s == nil || s.ctx.Err() != nil || s.pins.get(j.id) == "" {
		j.cleanup()
		g.note("", tailshare.ErrUntrusted)
		return
	}
	j.pin = s.pins.get(j.id)
	g.pending = append(g.pending, j)
	g.startNext()
}
func (g *desktopWindow) startNext() {
	s := g.session
	for a := g.next(s.ctx); a != nil; a = g.next(s.ctx) {
		g.current = len(g.running) - 1
		g.note("Ожидаем ответа • "+cleanLabel(a.id), nil)
		g.worker(func() {
			err := a.send(s.engine, s.pins)
			select {
			case g.callbacks <- func() {
				if g.session != s {
					return
				}
				g.finishJob(a)
				g.recordFailure(a, err)
				msg := "Доставлено • " + cleanLabel(a.id)
				if a.cmd == "probe" {
					msg = "Устройство доступно"
				}
				if errors.Is(err, context.Canceled) {
					msg = "Передача отменена"
					err = nil
				}
				g.note(msg, err)
				g.startNext()
			}:
				win.PostMessage(g.h, guiWake, 0, 0)
			case <-s.ctx.Done():
			}
		})
	}
}
func (g *desktopWindow) openSettings() {
	if g.session == nil {
		return
	}
	putText(g.quota, strconv.FormatInt(g.session.prefs.Quota>>20, 10))
	putText(g.rate, strconv.FormatInt(g.session.prefs.Rate>>10, 10))
	putText(g.streams, strconv.Itoa(g.session.prefs.Streams))
	g.limitError = ""
	g.nav(pageSettings)
}
func (g *desktopWindow) saveSettings() {
	s := g.session
	if s == nil {
		return
	}
	prefs, err := parseGUILimits(s.prefs, editText(g.quota), editText(g.rate), editText(g.streams))
	g.limitError = ""
	if err != nil {
		g.limitError = err.Error()
		g.invalidate()
		return
	}
	if prefs.Quota == s.prefs.Quota && prefs.Rate == s.prefs.Rate && prefs.Streams == s.prefs.Streams {
		g.nav(pageNetwork)
		return
	}
	if (len(g.running) > 0 || len(g.inbox.waiting) > 0) && !g.ask("Изменить ограничения?", "Все передачи и очередь будут остановлены.") {
		return
	}
	if g.session != s || g.closing {
		return
	}
	if err := prefs.save(s.dir); err != nil {
		g.limitError = err.Error()
		g.invalidate()
		return
	}
	g.reconnect(s.ip)
}
func (g *desktopWindow) sendClipboardImage() {
	s, id := g.session, g.peer
	if s == nil || s.pins.get(id) == "" {
		return
	}
	g.note("Подготовка снимка…", nil)
	g.worker(func() {
		j, err := clipImageJob(id)
		claimed := make(chan struct{})
		if !g.post(func() {
			close(claimed)
			if g.session != s {
				j.cleanup()
				return
			}
			if err != nil {
				g.note("", err)
				return
			}
			if !g.ask("Отправить изображение?", fmt.Sprintf("Снимок из буфера обмена • %s → %s", humanSize(j.source.Size()), cleanLabel(id))) || g.session != s {
				j.cleanup()
				return
			}
			g.queue(j)
		}) {
			j.cleanup()
			return
		}
		select {
		case <-claimed:
		case <-g.ctx.Done():
			j.cleanup()
		}
	})
}
func (g *desktopWindow) toggleDraft() {
	g.attachDraft = !g.attachDraft
	g.invalidate()
}

func attachmentDraft(include bool, value string) ([]tailshare.Part, string, error) {
	if !include {
		return nil, "", nil
	}
	kind, label := "text", "Текст"
	if linkScheme(value) != "" {
		kind, label = "link", "Ссылка"
	}
	parts := []tailshare.Part{{Kind: kind, Value: value}}
	if strings.TrimSpace(value) == "" || tailshare.ValidateParts(parts) != nil {
		return nil, "", errors.New("Введите текст или ссылку до 64 КиБ либо отключите добавление текста")
	}
	preview := []rune(strings.Join(strings.Fields(cleanLabel(value)), " "))
	if len(preview) > 110 {
		preview = append(preview[:110], '…')
	}
	caption := fmt.Sprintf("%s из редактора целиком • %s\n«%s»\n\n", label, humanSize(int64(len(value))), string(preview))
	return parts, caption, nil
}

func (g *desktopWindow) sendText() {
	value := editText(g.edit)
	if err := validateText(value); err != nil {
		g.note("", err)
		return
	}
	cmd := "text"
	if linkScheme(value) != "" {
		cmd = "send"
	}
	g.queue(job{cmd: cmd, id: g.peer, value: value})
}
func (g *desktopWindow) chooseFiles(folder bool) {
	s, id := g.session, g.peer
	var paths []string
	if folder {
		var buf [win.MAX_PATH]uint16
		info := win.BROWSEINFO{HwndOwner: g.h, LpszTitle: wide("Папка для отправки"), PszDisplayName: &buf[0], UlFlags: 0x51}
		g.modal = true
		pidl := win.SHBrowseForFolder(&info)
		g.modal = false
		if pidl == 0 {
			return
		}
		defer win.CoTaskMemFree(pidl)
		if !win.SHGetPathFromIDList(pidl, &buf[0]) {
			g.note("", errors.New("Выберите локальную папку"))
			return
		}
		paths = []string{syscall.UTF16ToString(buf[:])}
	} else {
		paths = g.files("Выберите файлы", false, true)
	}
	if g.session == s && g.peer == id {
		g.queuePaths(paths, folder, false)
	}
}

// Drag-and-drop never grants trust or bypasses the final confirmation. No file
// is opened (including network paths) before that dialog.
func (g *desktopWindow) drop(h win.HDROP) {
	defer win.DragFinish(h)
	if g.hasSelection() || g.modal || g.page != pageSend || g.session == nil || g.session.pins.get(g.peer) == "" {
		g.note("", errors.New("Сначала выберите доверенного получателя"))
		return
	}
	count := win.DragQueryFile(h, 0xffffffff, nil, 0)
	if count == 0 || count > 32 {
		g.note("", errors.New("Перетащите от 1 до 32 объектов"))
		return
	}
	paths := make([]string, 0, count)
	for i := range count {
		n := win.DragQueryFile(h, i, nil, 0)
		if n == 0 || n > 32767 {
			return
		}
		raw := make([]uint16, n+1)
		if win.DragQueryFile(h, i, &raw[0], n+1) != n {
			return
		}
		path := syscall.UTF16ToString(raw)
		if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || strings.Contains(path[2:], ":") {
			g.note("", errors.New("Перетащите объекты с локального диска"))
			return
		}
		paths = append(paths, path)
	}
	g.queuePaths(paths, false, true)
}

func (g *desktopWindow) queuePaths(paths []string, folder, dropped bool) bool {
	s, id := g.session, g.peer
	if len(paths) == 0 || s == nil {
		return false
	}
	if len(paths) > 32 {
		g.note("", errors.New("Выберите не более 32 объектов"))
		return false
	}
	pin := s.pins.get(id)
	if pin == "" {
		g.note("", tailshare.ErrUntrusted)
		return false
	}
	var value string
	if g.attachDraft {
		value = editText(g.edit)
	}
	parts, caption, err := attachmentDraft(g.attachDraft, value)
	if err != nil {
		g.note("", err)
		win.SetFocus(g.edit)
		return false
	}
	label := strings.Join(paths, "\n")
	if folder || dropped {
		label += "\n\nПапки отправляются со всем содержимым без архива."
	} else if len(paths) == 1 {
		if kind := contentLabel(filepath.Base(paths[0])); kind != "" {
			label = kind + " • " + label
		}
	}
	g.attachDraft = false
	g.invalidate()
	if !g.ask("Подтверждение отправки", fmt.Sprintf("Отправить на %s?\n\n%s%s", cleanLabel(id), caption, strings.ReplaceAll(label, "\r", ""))) || s != g.session || g.peer != id || g.closing || s.pins.get(id) != pin {
		return false
	}
	g.worker(func() {
		var j job
		var err error
		if dropped {
			err = localSelection(paths)
		}
		if err == nil && len(parts) > 0 {
			j, err = gatherBundle(id, paths, parts)
		} else if err == nil {
			j, err = gather(id, paths, folder || dropped)
		}
		if !g.post(func() {
			if err == nil && s.pins.get(id) != pin {
				err = tailshare.ErrUntrusted
			}
			if s != g.session || err != nil {
				j.cleanup()
				if s == g.session {
					g.note("", err)
				}
				return
			}
			g.queue(j)
		}) {
			j.cleanup()
		}
	})
	return true
}

func (g *desktopWindow) files(title string, save, multiple bool) []string {
	buf := make([]uint16, 65536)
	o := win.OPENFILENAME{HwndOwner: g.h, LpstrTitle: wide(title), LpstrFile: &buf[0], NMaxFile: uint32(len(buf)), Flags: win.OFN_EXPLORER | win.OFN_NOCHANGEDIR | win.OFN_DONTADDTORECENT | win.OFN_PATHMUSTEXIST | win.OFN_HIDEREADONLY}
	o.LStructSize = uint32(unsafe.Sizeof(o))
	g.modal = true
	defer func() { g.modal = false }()
	if save {
		// Never prefill an untrusted name or silently replace an existing file.
		o.Flags |= win.OFN_NOTESTFILECREATE
		if !win.GetSaveFileName(&o) {
			return nil
		}
	} else {
		o.Flags |= win.OFN_FILEMUSTEXIST | win.OFN_NODEREFERENCELINKS
		if multiple {
			o.Flags |= win.OFN_ALLOWMULTISELECT
		}
		if !win.GetOpenFileName(&o) {
			return nil
		}
	}
	return dialogPaths(buf)
}
func dialogPaths(buf []uint16) []string {
	var parts []string
	for len(buf) > 0 && buf[0] != 0 {
		n := 0
		for n < len(buf) && buf[n] != 0 {
			n++
		}
		if n == len(buf) {
			return nil
		}
		parts = append(parts, syscall.UTF16ToString(buf[:n]))
		buf = buf[n+1:]
	}
	if len(parts) < 2 {
		return parts
	}
	for i := 1; i < len(parts); i++ {
		parts[i] = filepath.Join(parts[0], parts[i])
	}
	return parts[1:]
}
func (g *desktopWindow) save(e tailshare.Event) {
	title := "Сохранить копию под новым именем"
	if e.Kind == "batch" {
		title = "Введите имя новой папки для полученного набора"
	}
	paths := g.files(title, true, false)
	if len(paths) == 0 {
		return
	}
	path := paths[0]
	if !filepath.IsAbs(path) || strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		g.note("", os.ErrInvalid)
		return
	}
	s := g.session
	g.worker(func() {
		var err error
		if e.Kind == "batch" {
			err = exportBatch(e.Path, path)
		} else {
			err = export(e.Path, path)
		}
		g.post(func() {
			if g.session == s {
				g.note("Копия сохранена", err)
			}
		})
	})
}
func (g *desktopWindow) importQR() {
	paths := g.files("Открыть QR-код • PNG или JPEG", false, false)
	if len(paths) == 0 {
		return
	}
	s := g.session
	g.worker(func() {
		raw, err := readPairingImage(paths[0])
		g.post(func() {
			if g.session != s {
				return
			}
			if err != nil {
				g.note("", err)
				return
			}
			g.checkPair(raw)
		})
	})
}

func formatKey(fp string) string {
	if len(fp) == 64 {
		return fp[:32] + "\r\n" + fp[32:]
	}
	return fp
}

func (c *canvas) failureButton(x, y int32) {
	c.button(x, y, 110, 30, "failureList", "", fmt.Sprintf("Ошибки • %d", len(c.failures)), rose, red, c.showFailures)
}

func (g *desktopWindow) showFailures() {
	s := g.session
	if g.modal || s == nil {
		return
	}
	menu := win.CreatePopupMenu()
	if menu == 0 {
		return
	}
	defer win.DestroyMenu(menu)
	snapshot := append([]failure(nil), g.failures...)
	for i, f := range snapshot {
		label := strings.ReplaceAll(cleanLabel(f.tag+"   "+f.label+" → "+f.peer+"   •   "+f.reason), "&", "&&")
		item := win.MENUITEMINFO{FMask: win.MIIM_ID | win.MIIM_STRING, WID: uint32(i + 1), DwTypeData: wide(label)}
		item.CbSize = uint32(unsafe.Sizeof(item))
		win.InsertMenuItem(menu, uint32(i), true, &item)
	}
	var pos win.POINT
	win.GetCursorPos(&pos)
	g.modal = true
	index := int(win.TrackPopupMenu(menu, win.TPM_RETURNCMD|win.TPM_RIGHTBUTTON, pos.X, pos.Y, 0, g.h, nil)) - 1
	g.modal = false
	if index < 0 || index >= len(snapshot) || s != g.session {
		return
	}
	f := snapshot[index]
	details := cleanLabel(f.label+" → "+f.peer) + "\n\n" + cleanLabel(f.reason)
	if f.retry != nil {
		paths := []string{f.retry.value}
		if len(f.retry.parts) > 0 {
			paths = nil
			for _, j := range f.retry.parts {
				paths = append(paths, j.value)
			}
		}
		details += "\n\n" + cleanLabel(strings.Join(paths, " • "))
		g.modal = true
		action := win.MessageBox(g.h, wide(details+"\n\nПовторить отправку?\n«Нет» удалит запись из списка."), wide("Передача "+f.tag), win.MB_YESNOCANCEL|win.MB_DEFBUTTON3|win.MB_ICONQUESTION)
		g.modal = false
		if g.session != s {
			return
		}
		if action == win.IDYES {
			if err := g.retryFailure(f.tag, s.pins); err != nil {
				g.note("", err)
				return
			}
			g.startNext()
			return
		}
		if action != win.IDNO {
			return
		}
	} else if !g.ask("Удалить запись об ошибке?", details) {
		return
	}
	g.dismissFailure(f.tag)
	g.invalidate()
}
