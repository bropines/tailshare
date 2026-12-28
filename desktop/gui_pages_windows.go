//go:build legacy_gui

package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bropines/tailshare"
	"github.com/lxn/win"
)

const railWidth = 240

func (c *canvas) render() {
	c.box(0, 0, c.width, c.height, 0, rail)
	c.sidebar()
	x, w := int32(railWidth+26), c.width-railWidth-52
	c.box(railWidth, 0, c.width-railWidth+12, c.height+12, 10, line)
	c.box(railWidth+1, 1, c.width-railWidth+11, c.height+11, 9, fog)
	c.box(railWidth+1, 65, c.width-railWidth, 1, 0, line)
	left := x - 8
	for i, tab := range []struct {
		name, icon string
		page       int
		width      int32
	}{
		{"Отправить", "\ue724", pageSend, 128}, {"Входящие", "\ue896", pageInbox, 144}, {"Сопряжение", "\ue8a7", pagePair, 144}, {"Сеть", "\ue968", pageNetwork, 94},
	} {
		key := fmt.Sprint("page", i)
		active := c.page == tab.page || tab.page == pageNetwork && c.page == pageSettings
		if c.hover == key {
			c.box(left, 13, tab.width-6, 40, 5, rail2)
		}
		color := muted
		if active {
			color = ink
			c.box(left+10, 62, tab.width-26, 3, 2, c.textColor(sea))
		}
		c.symbol(left+7, 13, 22, 40, 16, color, tab.icon)
		c.bold(left+36, 13, tab.width-42, 40, 14, color, tab.name)
		if i == 1 && len(c.inbox.waiting) > 0 {
			c.box(left+110, 22, 22, 22, 11, sea)
			c.labelCenter(left+110, 22, 22, 22, 12, white, fmt.Sprint(len(c.inbox.waiting)))
		}
		c.action(key, left, 13, tab.width-6, 40, func() {
			c.nav(tab.page)
			if tab.page == pageNetwork {
				c.refresh()
			}
		})
		left += tab.width
	}
	c.button(x+w-95, 16, 95, 34, "tray", "\ue972", "В трей", white, ink, c.hide)
	if c.page == pageNetwork {
		c.networkPage(x, w)
	} else if c.session == nil {
		c.heading(x, w, "Подключение", "Выберите доступную сеть на этом компьютере.")
		c.button(x, 202, 202, 46, "connect", "\ue968", "Открыть настройки", sea, white, func() { c.nav(pageNetwork) })
	} else {
		switch c.page {
		case pageSend:
			c.sendPage(x, w)
		case pageInbox:
			c.inboxPage(x, w)
		case pagePair:
			c.pairPage(x, w)
		case pageSettings:
			c.settingsPage(x, w)
		}
	}
	c.footer(x, w)
}

func (c *canvas) sidebar() {
	win.DrawIconEx(c.dc, c.px(21), c.px(17), c.icon.HIcon, c.px(32), c.px(32), 0, 0, 3)
	c.bold(64, 12, 158, 42, 21, ink, "TailShare")
	name, caption, dot := "Нет подключения", "Выберите сеть", fieldLine
	if c.session != nil {
		name = c.session.name
		if name == "" {
			name = c.session.id
		}
		caption = "Tailscale  ·  " + c.session.network.selfIP.String()
		if c.session.local != nil {
			caption = "LAN  ·  " + c.session.ip
		}
		dot = c.textColor(sea)
	}
	bg := white
	if c.hover == "network" {
		bg = rail2
	}
	c.box(13, 80, 214, 78, 8, line)
	c.box(14, 81, 212, 76, 7, bg)
	c.box(28, 101, 8, 8, 4, dot)
	c.bold(45, 91, 150, 26, 15, ink, name)
	c.symbol(196, 92, 18, 24, 12, muted, "\ue76c")
	c.label(28, 119, 189, 25, 13, muted, caption)
	c.action("network", 13, 80, 214, 78, func() { c.nav(pageNetwork); c.refresh() })
	c.bold(22, 178, 164, 32, 14, ink, fmt.Sprintf("Устройства  ·  %d", len(c.peers)))
	c.button(192, 178, 34, 32, "refresh", "\ue72c", "", rail, muted, c.refresh)
	count := int((c.height - 368) / 62)
	if len(c.peers) == 0 {
		msg := "Устройств пока нет"
		if c.refreshing || c.switching {
			msg = "Идёт поиск…"
		}
		c.label(22, 232, 196, 26, 14, ink, msg)
		c.label(22, 259, 196, 22, 13, muted, "Обновить список  ·  F5")
	}
	c.peerOffset = min(c.peerOffset, max(0, len(c.peers)-count))
	for i, p := range c.peers[c.peerOffset:] {
		if i >= count {
			break
		}
		y := int32(219 + i*62)
		key := "peer" + p.id
		bg := rail
		if p.id == c.peer {
			bg = rail2
		} else if key == c.hover {
			bg = white
		}
		c.box(10, y, 220, 56, 6, bg)
		if p.id == c.peer {
			c.box(10, y+15, 3, 26, 2, c.textColor(sea))
		}
		tint, fg := white, muted
		if p.trusted {
			tint, fg = light, sea
		}
		c.box(23, y+10, 36, 36, 18, tint)
		name := p.name
		if name == "" {
			name = p.id
		}
		c.text(23, y+10, 36, 36, 16, 600, fg, shortName(name), "Segoe UI", win.DT_CENTER)
		if p.online {
			c.box(47, y+34, 13, 13, 7, bg)
			c.box(49, y+36, 9, 9, 5, c.textColor(sea))
		}
		c.bold(69, y+5, 128, 24, 14, ink, name)
		c.label(69, y+28, 150, 22, 12, muted, p.id)
		if p.trusted {
			c.symbol(200, y+7, 17, 20, 13, sea, "\ue73e")
		}
		c.action(key, 10, y, 220, 56, func() {
			if c.session != nil {
				c.selectPeer(p.id)
			}
		})
	}
	if len(c.peers) > count {
		y := c.height - 147
		c.button(16, y, 38, 31, "prev", "\ue76b", "", rail2, ink, func() { c.peerOffset = max(0, c.peerOffset-count) })
		c.labelCenter(55, y, 130, 31, 13, muted, fmt.Sprintf("%d–%d / %d", c.peerOffset+1, min(len(c.peers), c.peerOffset+count), len(c.peers)))
		c.button(186, y, 38, 31, "next", "\ue76c", "", rail2, ink, func() { c.peerOffset = min(len(c.peers)-count, c.peerOffset+count) })
	}
	c.button(14, c.height-103, 212, 38, "add", "\ue710", "Добавить устройство", white, ink, func() { putText(c.addr, ""); putText(c.key, ""); c.nav(pagePair) })
	c.symbol(19, c.height-48, 20, 32, 14, muted, "\ue72e")
	c.label(47, c.height-48, 140, 32, 12, muted, "Защищено mTLS")
	c.button(191, c.height-48, 34, 32, "exit", "\ue7e8", "", rail, muted, c.exit)
}
func (c *canvas) heading(x, w int32, title, subtitle string) {
	c.bold(x, 83, w, 42, 27, ink, title)
	c.label(x, 126, w, 24, 14, muted, subtitle)
}
func (c *canvas) footer(x, w int32) {
	y := c.height - 65
	c.box(railWidth+1, y, c.width-railWidth, 66, 0, fog)
	c.box(railWidth, y, c.width-railWidth+2, 1, 0, line)
	icon, color := "\ue73e", sea
	if c.problem {
		icon, color = "\ue783", red
	}
	if n := len(c.running); n > 0 {
		c.current = min(c.current, n-1)
		a := c.running[c.current]
		title := a.id
		if a.priority() > 0 {
			name := filepath.Base(a.value)
			if a.cmd == "files" {
				name = fmt.Sprintf("Набор • %d", len(a.parts)+len(a.inline))
			}
			title = name + "  →  " + title
		}
		msg := "Подготовка или ожидание ответа…"
		if e := a.progress; e.Total > 0 {
			msg = fmt.Sprintf("%d%%  •  %s / %s%s", e.Done*100/e.Total, humanSize(e.Done), humanSize(e.Total), rateText(e))
			c.box(railWidth, y, int32(int64(c.width-railWidth)*e.Done/e.Total), 3, 0, sea)
		}
		titleWidth := w - 245
		if len(c.failures) > 0 {
			c.failureButton(x+w-350, y+5)
			titleWidth -= 116
		}
		c.bold(x, y+5, titleWidth, 26, 14, ink, title)
		c.label(x, y+32, w-245, 22, 13, muted, msg)
		c.button(x+w-234, y+14, 70, 36, "rotate", "", fmt.Sprintf("%d / %d ›", c.current+1, n), light, sea, func() {
			if len(c.running) > 0 {
				c.current = (c.current + 1) % len(c.running)
			}
		})
		c.button(x+w-158, y+14, 79, 36, "clear", "", fmt.Sprintf("Сброс %d", len(c.pending)), fog, ink, c.clear)
		c.button(x+w-72, y+14, 72, 36, "cancel"+a.tag, "", "Стоп", rose, red, a.cancel)
		return
	}
	c.symbol(x, y, 23, 65, 18, color, icon)
	width := w - 35
	if len(c.failures) > 0 {
		width -= 116
		c.failureButton(x+w-110, y+16)
	}
	status := c.status
	if status == "Подключено" && c.session != nil {
		status = "Готово к передаче"
		if len(c.inbox.waiting) > 0 {
			status = fmt.Sprintf("Входящие передачи  ·  %d", len(c.inbox.waiting))
		}
	}
	if status != "" {
		c.label(x+32, y, width, 65, 14, color, status)
	}
}
func (c *canvas) sendPage(x, w int32) {
	if c.sharedDraft != nil {
		c.draftPage(x, w)
		return
	}
	if len(c.selection) > 0 {
		c.selectionPage(x, w)
		return
	}
	if c.peer == "" || c.session.pins.get(c.peer) == "" {
		subtitle, title, hint := "Выберите получателя в списке устройств.", "Выберите устройство слева", "После выбора можно передать файлы, папку, текст или ссылку."
		if len(c.peers) == 0 {
			subtitle, title, hint = "Сначала настройте обмен между устройствами.", "Добавьте устройство", "Откройте TailShare на втором устройстве и отсканируйте ваш QR-код."
		}
		c.heading(x, w, "Отправить", subtitle)
		y := int32(170)
		h := c.height - y - 87
		c.box(x, y, w, h, 16, white)
		cx, cy := x+w/2, y+h/2
		c.box(cx-40, cy-119, 80, 80, 40, light)
		c.symbol(cx-40, cy-119, 80, 80, 34, sea, "\ue724")
		c.text(x+20, cy-20, w-40, 32, 20, 600, ink, title, "Segoe UI", win.DT_CENTER)
		c.labelCenter(x+10, cy+18, w-20, 25, 14, muted, hint)
		c.button(cx-113, cy+68, 226, 40, "pair", "\ue8a7", "Показать мой QR-код", sea, white, func() { c.nav(pagePair) })
		return
	}
	name := c.peer
	for _, p := range c.peers {
		if p.id == c.peer && p.name != "" {
			name = p.name
		}
	}
	c.heading(x, w-160, name, "Получатель  ·  "+c.peer)
	c.button(x+w-150, 97, 150, 36, "probe", "\ue968", "Проверить связь", white, ink, func() { c.queue(job{cmd: "probe", id: c.peer}) })
	y := int32(170)
	bw := (w - 12) / 2
	for i, a := range []struct{ title, desc, icon string }{
		{"Файлы и фото", "Выберите или перетащите", "\ue8a5"},
		{"Папка", "Со всем содержимым", "\ue8b7"},
	} {
		left := x + int32(i)*(bw+12)
		key := "attachment" + a.icon
		bg := white
		if key == c.hover || key == c.down {
			bg = light
		}
		c.box(left, y, bw, 88, 14, bg)
		tint := light
		if i == 1 {
			tint = 0xe4eeff
		}
		c.box(left+17, y+22, 44, 44, 9, tint)
		c.attachment(left+23, y+28, i == 1)
		if c.attachDraft {
			a.desc = "С текстом из редактора"
		}
		c.bold(left+76, y+17, bw-114, 27, 16, ink, a.title)
		c.label(left+76, y+44, bw-109, 24, 13, muted, a.desc)
		c.symbol(left+bw-32, y+29, 20, 30, 13, muted, "\ue76c")
		c.action(key, left, y, bw, 88, func() { c.chooseFiles(i == 1) })
	}
	y += 100
	h := c.height - y - 87
	c.box(x, y, w, h, 15, white)
	c.bold(x+20, y+11, w-355, 40, 16, ink, "Текст или ссылка")
	if !c.attachDraft {
		c.button(x+w-330, y+14, 150, 34, "pasteImage", "\ue91b", "Фото из буфера", white, ink, c.sendClipboardImage)
	}
	c.button(x+w-171, y+14, 151, 34, "paste", "\ue77f", "Вставить текст", white, ink, func() {
		value, err := readClip()
		if err == nil {
			err = validateText(value)
		}
		if err != nil {
			c.note("", err)
			return
		}
		putText(c.edit, strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\n", "\r\n"))
		win.SetFocus(c.edit)
	})
	c.field(c.edit, x+19, y+60, w-38, h-127)
	if c.attachDraft {
		c.button(x+19, y+h-54, 231, 38, "draft", "\ue73e", "С файлами или папкой", light, sea, c.toggleDraft)
		c.label(x+268, y+h-54, w-286, 38, 13, muted, "Выберите файлы или папку выше")
	} else {
		c.button(x+19, y+h-54, 254, 38, "draft", "\ue723", "Добавить к файлам или папке", white, ink, c.toggleDraft)
		c.label(x+291, y+h-54, w-458, 38, 13, muted, "До 64 КиБ")
		c.button(x+w-158, y+h-54, 139, 38, "send", "\ue724", "Отправить", sea, white, c.sendText)
	}
}
func (c *canvas) labelCenter(x, y, w, h, sz int32, color int, v string) {
	c.text(x, y, w, h, sz, 400, color, v, "Segoe UI", win.DT_CENTER)
}
func (c *canvas) pairPage(x, w int32) {
	c.heading(x, w, "Сопряжение", "Отсканируйте код на втором устройстве и сверьте оба отпечатка.")
	s := c.session
	y := int32(170)
	h := c.height - y - 87
	card := min(int32(344), max(int32(260), w*2/5))
	c.box(x, y, card, h, 16, white)
	c.bold(x+18, y+13, card-115, 30, 16, ink, "Мой QR-код")
	c.button(x+card-90, y+12, 72, 32, "fingerprint", "", "Ключ", white, ink, func() {
		c.modal = true
		defer func() { c.modal = false }()
		win.MessageBox(c.h, wide(s.id+"\n\n"+s.fp[:32]+"\n"+s.fp[32:]), wide("Мой отпечаток SHA-256"), win.MB_OK)
	})
	size := min(card-40, h-157)
	c.code(x+(card-size)/2, y+52+(h-144-size)/2, size)
	c.text(x+15, y+h-88, card-30, 24, 14, 400, muted, s.id, "Consolas", win.DT_CENTER)
	c.button(x+18, y+h-55, card-36, 37, "copykey", "\ue8c8", "Скопировать SHA-256", white, ink, func() { c.note("Отпечаток скопирован", writeClip(s.fp)) })
	x += card + 12
	w -= card + 12
	c.box(x, y, w, h, 16, white)
	c.bold(x+18, y+13, w-36, 30, 16, ink, "Второе устройство")
	c.button(x+18, y+51, w-36, 37, "qr", "\ue8a5", "Загрузить QR-код из файла", light, sea, c.importQR)
	extra := min(int32(26), (h-355)/4)
	title := "ID узла Tailscale"
	if s.local != nil {
		title = "Локальный IPv4"
	}
	c.label(x+18, y+96+extra, w-36, 24, 14, muted, title)
	c.field(c.addr, x+18, y+124+extra, w-36, 40)
	c.label(x+18, y+169+2*extra, w-36, 24, 14, muted, "Отпечаток SHA-256 или код TailShare")
	c.field(c.key, x+18, y+195+2*extra, w-36, 61+extra)
	if c.peer != "" && s.pins.get(c.peer) != "" {
		c.button(x+18, y+261+3*extra, w-36, 31, "revoke", "", "Отозвать доверие  ·  "+c.peer, rose, red, c.revoke)
	}
	c.button(x+18, y+h-55, w-36, 37, "pin", "\ue72e", "Сверить и подтвердить", sea, white, c.pin)
}
func (c *canvas) networkPage(x, w int32) {
	c.heading(x, w, "Сеть", "Смена сети завершит текущие передачи. Ключи сетей хранятся отдельно.")
	if c.session != nil {
		c.button(x+w-171, 86, 171, 36, "limits", "\ue713", "Ограничения", light, sea, c.openSettings)
	}
	y := int32(180)
	c.box(x, y, w, 97, 16, white)
	c.symbol(x+15, y+21, 55, 55, 28, sea, "\ue968")
	c.bold(x+77, y+16, w-266, 30, 18, ink, "Tailscale")
	c.label(x+77, y+48, w-266, 27, 14, muted, "Через установленный клиент")
	label := "Подключить"
	if c.session != nil && c.session.local == nil {
		label = "Перезапустить"
	}
	c.button(x+w-175, y+28, 157, 42, "ts", "", label, sea, white, func() { c.connect("") })
	y += 111
	h := c.height - y - 87
	c.box(x, y, w, h, 16, white)
	c.bold(x+20, y+14, w-199, 28, 18, ink, "Локальная сеть")
	c.label(x+20, y+45, w-40, 25, 14, muted, "Обнаружение объявляет ваш IP и открытый отпечаток в выбранной подсети.")
	c.button(x+w-151, y+10, 132, 36, "scan", "\ue72c", "Обновить", fog, sea, c.refresh)
	n := int((h - 121) / 51)
	c.netIndex = min(c.netIndex, max(0, len(c.lanIPs)-n))
	if len(c.lanIPs) == 0 {
		c.label(x+20, y+81, w-40, 34, 14, muted, "Нет доступных частных IPv4-адресов")
	}
	for i, ip := range c.lanIPs[c.netIndex:] {
		if i >= n {
			break
		}
		yy := y + 80 + int32(i)*51
		c.mono(x+20, yy, w-200, 38, ink, ip)
		if c.session != nil && ip == c.session.ip {
			c.bold(x+w-151, yy, 130, 38, 14, sea, "Подключено")
		} else {
			c.button(x+w-151, yy, 132, 38, "lan"+ip, "", "Включить LAN", light, sea, func() {
				if c.ask("Включить LAN?", "Только для доверенной сети. Разрешить обнаружение и входящие подключения через "+ip+"?") {
					c.connect(ip)
				}
			})
		}
	}
	if len(c.lanIPs) > n {
		c.button(x+18, y+h-41, 42, 32, "up", "\ue76b", "", fog, ink, func() { c.netIndex = max(0, c.netIndex-n) })
		c.button(x+68, y+h-41, 42, 32, "down", "\ue76c", "", fog, ink, func() { c.netIndex = min(len(c.lanIPs)-n, c.netIndex+n) })
	}
	c.button(x+w-151, y+h-41, 132, 32, "quit", "", "Выйти", rose, red, c.exit)
}

func (c *canvas) inboxPage(x, w int32) {
	b := c.inbox
	count := len(b.waiting) + len(b.history)
	c.heading(x, w-160, "Входящие", fmt.Sprintf("Ожидают решения или приёма • %d      Получено • %d", len(b.waiting), len(b.history)))
	y := int32(181)
	h := c.height - 268
	c.box(x, y, w, h, 16, white)
	if count == 0 {
		inbox := c.session.inbox
		c.button(x+w/2-104, y+h/2+87, 208, 42, "saved", "\ue8b7", "Папка входящих", light, sea, func() { win.ShellExecute(c.h, wide("open"), wide(inbox), nil, nil, win.SW_SHOW) })
		c.symbol(x, y+h/2-89, w, 70, 44, sea, "\ue896")
		c.labelCenter(x+20, y+h/2, w-40, 32, 19, ink, "Входящих передач пока нет")
		c.labelCenter(x+20, y+h/2+38, w-40, 26, 14, muted, "Каждый запрос потребует вашего согласия.")
		return
	}
	c.inIndex = min(max(0, c.inIndex), count-1)
	i := c.inIndex
	c.button(x+w-152, 102, 38, 38, "back", "\ue76b", "", white, ink, func() { c.inIndex = max(0, i-1) })
	c.labelCenter(x+w-114, 102, 76, 38, 14, ink, fmt.Sprintf("%d / %d", i+1, count))
	c.button(x+w-38, 102, 38, 38, "forward", "\ue76c", "", white, ink, func() { c.inIndex = min(i+1, count-1) })
	var e tailshare.Event
	if i < len(b.waiting) {
		e = b.waiting[i]
	} else {
		e = b.history[i-len(b.waiting)]
	}
	kind := map[string]string{"link": "Ссылка", "text": "Текст", "image": "Изображение", "file": "Файл", "batch": "Набор"}[e.Kind]
	if e.Kind == "file" {
		if label := contentLabel(e.Name); label != "" {
			kind = label
		}
	}
	c.symbol(x+14, y+16, 53, 52, 28, sea, "\ue896")
	c.bold(x+78, y+11, w-100, 34, 19, ink, kind+"   •   "+humanSize(e.Total))
	c.label(x+78, y+43, w-100, 26, 15, muted, "От кого   •   "+e.PeerID)
	c.box(x+20, y+85, w-40, 1, 0, line)
	if e.Name != "" {
		name := e.Name
		if e.Kind == "batch" {
			name = fmt.Sprintf("Объектов в наборе • %d", e.Count)
		}
		c.bold(x+25, y+99, w-50, 36, 18, ink, name)
	}
	switch e.Type {
	case "offer":
		c.bold(x+25, y+146, w-50, 39, 21, ink, "Принять передачу?")
		c.label(x+25, y+187, w-50, 34, 15, muted, "Запрос действует одну минуту. Содержимое не откроется автоматически.")
		c.button(x+24, y+h-72, 147, 45, "accept"+e.ID, "\ue73e", "Принять", sea, white, func() { c.decide(e, true) })
		c.button(x+183, y+h-72, 138, 45, "reject"+e.ID, "", "Отклонить", rose, red, func() { c.decide(e, false) })
	case "received":
		if e.Path != "" {
			c.label(x+25, y+148, w-50, 28, 15, muted, "Сохранено в папке входящих под локальным именем")
			c.mono(x+25, y+182, w-50, 28, ink, filepath.Base(e.Path))
			col := min(int32(210), (w-68)/3)
			c.button(x+24, y+h-72, col, 45, "export"+e.ID, "\ue74e", "Сохранить копию", sea, white, func() { c.save(e) })
			c.button(x+34+col, y+h-72, col, 45, "folder"+e.ID, "\ue8b7", "Папка входящих", fog, ink, func() {
				win.ShellExecute(c.h, wide("open"), wide(c.session.inbox), nil, nil, win.SW_SHOW)
			})
			c.button(x+44+2*col, y+h-72, col, 45, "copyPath"+e.ID, "\ue8c8", "Копировать путь", fog, ink, func() {
				c.note("Путь скопирован", writeClip(e.Path))
			})
		} else {
			t := e.Text + e.URL
			r := c.rect(x+24, y+105, w-48, h-216)
			old := win.SelectObject(c.dc, win.HGDIOBJ(c.font(17, 400, "Segoe UI")))
			win.SetTextColor(c.dc, colorRef(c.textColor(ink)))
			win.DrawTextEx(c.dc, wide(t), -1, &r, win.DT_WORDBREAK|win.DT_NOPREFIX|win.DT_END_ELLIPSIS, nil)
			win.SelectObject(c.dc, old)
			c.button(x+24, y+h-72, 210, 45, "copy"+e.ID, "\ue8c8", "Скопировать всё", sea, white, func() { c.note("Скопировано", writeClip(t)) })
			if scheme := linkScheme(e.URL); scheme != "" {
				c.button(x+244, y+h-72, 123, 45, "open"+e.ID, "", "Открыть", light, sea, func() { c.openLink(e.URL) })
				c.button(x+377, y+h-72, 138, 45, "app"+e.ID, "", "Программа…", fog, ink, func() { c.setHandler(e.URL, false) })
				if app := c.session.prefs.Apps[scheme]; app != "" {
					c.button(x+w-101, y+h-72, 80, 45, "reset"+e.ID, "", "Сброс", fog, ink, func() { c.setHandler(e.URL, true) })
					c.label(x+24, y+h-104, w-48, 22, 13, muted, scheme+"://  →  "+filepath.Base(app))
				}
			}
		}
	default:
		c.label(x+25, y+154, w-50, 32, 17, ink, "Приём   •   "+humanSize(e.Done)+" / "+humanSize(e.Total)+rateText(e))
		c.box(x+25, y+201, w-50, 6, 3, line)
		if e.Total > 0 {
			c.box(x+25, y+201, int32(int64(w-50)*e.Done/e.Total), 6, 3, sea)
		}
		c.button(x+24, y+h-72, 155, 45, "stop"+e.ID, "", "Остановить", rose, red, func() { c.note("Приём остановлен", c.session.engine.Cancel(e.ID)) })
	}
}

func (c *canvas) settingsPage(x, w int32) {
	c.heading(x, w, "Ограничения", "Настройки текущей сети применяются после переподключения.")
	y := int32(181)
	c.box(x, y, w, 344, 16, white)
	row := func(dy int32, h win.HWND, title, hint string) {
		c.bold(x+20, y+dy, w-225, 28, 17, ink, title)
		c.label(x+20, y+dy+28, w-225, 25, 14, muted, hint)
		c.field(h, x+w-184, y+dy+4, 164, 45)
	}
	row(12, c.quota, "Квота входящих, МиБ", "От 1 МиБ до 8 ТиБ, включая частичные файлы")
	c.box(x+20, y+78, w-40, 1, 0, line)
	row(91, c.rate, "Скорость отдачи, КиБ/с", "От 64 КиБ/с или 0 без ограничения")
	c.box(x+20, y+157, w-40, 1, 0, line)
	row(170, c.streams, "Максимум потоков", fmt.Sprintf("От 1 до %d на каждое направление. 0 — авто", tailshare.StreamLimit))
	if c.limitError != "" {
		c.label(x+20, y+234, w-40, 28, 14, red, c.limitError)
	} else {
		c.label(x+20, y+234, w-40, 28, 14, muted, "Число потоков меняется по ходу передачи в пределах лимита.")
	}
	c.button(x+20, y+277, 242, 46, "saveLimits", "", "Сохранить и подключиться", sea, white, c.saveSettings)
	c.button(x+276, y+277, 110, 46, "backNetwork", "", "Назад", fog, ink, func() { c.nav(pageNetwork) })
}
