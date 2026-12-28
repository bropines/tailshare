package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bropines/tailshare"
	"github.com/lxn/win"
)

const railWidth = 252

func (c *canvas) render() {
	c.box(0, 0, c.width+2, c.height+2, 0, fog)
	c.sidebar()
	x, w := int32(railWidth+28), c.width-railWidth-56
	c.box(railWidth, 0, c.width-railWidth+2, 71, 0, white)
	c.box(railWidth, 71, c.width-railWidth+2, 1, 0, line)
	for i, tab := range []struct {
		name, icon string
		page       int
	}{
		{"Отправить", "\ue724", pageSend}, {"Входящие", "\ue896", pageInbox}, {"Сопряжение", "\ue8a7", pagePair}, {"Сеть", "\ue968", pageNetwork},
	} {
		spacing := min(int32(151), (c.width-x-108)/4)
		left := x + int32(i)*spacing
		tabWidth := spacing - 4
		if i == 3 {
			tabWidth = 95
		}
		tt := muted
		key := fmt.Sprint("page", i)
		if c.hover == key {
			c.box(left, 16, tabWidth, 40, 9, fog)
		}
		if c.page == tab.page {
			tt = sea
			c.box(left+6, 68, tabWidth-12, 3, 1, sea)
		}
		c.symbol(left, 17, 30, 38, 17, tt, tab.icon)
		c.bold(left+32, 16, 113, 38, 15, tt, tab.name)
		if i == 1 && len(c.inbox.waiting) > 0 {
			c.box(left+116, 24, 24, 23, 11, sea)
			c.text(left+116, 24, 24, 23, 13, 600, white, fmt.Sprint(len(c.inbox.waiting)), "Segoe UI", win.DT_CENTER)
		}
		c.action(key, left, 15, tabWidth, 42, func() {
			c.nav(tab.page)
			if tab.page == pageNetwork {
				c.refresh()
			}
		})
	}
	c.button(c.width-112, 17, 92, 38, "tray", "\ue972", "В трей", fog, muted, c.hide)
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
	c.box(0, 0, railWidth, c.height+3, 0, rail)
	win.DrawIconEx(c.dc, c.px(21), c.px(20), c.icon.HIcon, c.px(36), c.px(36), 0, 0, 3)
	c.bold(68, 13, 168, 47, 24, white, "TailShare")
	c.box(18, 86, 216, 74, 13, rail2)
	name, caption, dot := "Нет подключения", "Выберите сеть", dim
	if c.session != nil {
		name = c.session.name
		if name == "" {
			name = c.session.id
		}
		caption = "Tailscale   •   " + c.session.network.selfIP.String()
		if c.session.local != nil {
			caption = "LAN   •   " + c.session.ip
		}
		dot = mint
	}
	c.box(31, 107, 9, 9, 5, dot)
	c.bold(49, 95, 172, 29, 16, white, name)
	c.label(31, 125, 193, 23, 13, dim, caption)
	c.action("network", 18, 86, 216, 74, func() { c.nav(pageNetwork); c.refresh() })
	c.bold(22, 181, 170, 32, 12, dim, fmt.Sprintf("УСТРОЙСТВА    %d", len(c.peers)))
	c.button(198, 180, 34, 32, "refresh", "\ue72c", "", rail, dim, c.refresh)
	count := int((c.height - 370) / 66)
	if len(c.peers) == 0 {
		msg := "Устройств пока нет"
		if c.refreshing || c.switching {
			msg = "Идёт поиск…"
		}
		c.label(22, 236, 205, 27, 15, white, msg)
		c.label(22, 265, 215, 23, 13, dim, "Обновить список  •  F5")
	}
	c.peerOffset = min(c.peerOffset, max(0, len(c.peers)-count))
	for i, p := range c.peers[c.peerOffset:] {
		if i >= count {
			break
		}
		y := int32(224 + i*66)
		key := "peer" + p.id
		bg := rail
		if p.id == c.peer {
			bg = 0x235259
		} else if key == c.hover {
			bg = rail2
		}
		c.box(14, y, 224, 59, 11, bg)
		color := dim
		if p.trusted {
			color = mint
		}
		c.box(25, y+12, 35, 35, 18, 0x325361)
		c.text(25, y+12, 35, 35, 16, 600, color, shortName(p.name), "Segoe UI", win.DT_CENTER)
		if p.online {
			c.box(49, y+36, 12, 12, 6, bg)
			c.box(51, y+38, 8, 8, 4, mint)
		}
		name := p.name
		if name == "" {
			name = p.id
		}
		c.bold(71, y+6, 139, 25, 15, white, name)
		c.label(71, y+30, 156, 22, 12, dim, p.id)
		if p.trusted {
			c.symbol(210, y+10, 18, 18, 13, mint, "\ue73e")
		}
		c.action(key, 14, y, 224, 59, func() {
			if c.session != nil {
				c.selectPeer(p.id)
			}
		})
	}
	if len(c.peers) > count {
		y := c.height - 149
		c.button(21, y, 38, 31, "prev", "\ue76b", "", rail2, white, func() { c.peerOffset = max(0, c.peerOffset-count) })
		c.label(79, y, 100, 31, 13, dim, fmt.Sprintf("%d–%d / %d", c.peerOffset+1, min(len(c.peers), c.peerOffset+count), len(c.peers)))
		c.button(193, y, 38, 31, "next", "\ue76c", "", rail2, white, func() { c.peerOffset = min(len(c.peers)-count, c.peerOffset+count) })
	}
	c.button(18, c.height-99, 216, 42, "add", "\ue710", "Добавить устройство", rail2, mint, func() {
		putText(c.addr, "")
		putText(c.key, "")
		c.nav(pagePair)
	})
	c.symbol(24, c.height-43, 21, 30, 13, dim, "\ue72e")
	c.label(51, c.height-43, 132, 30, 12, dim, "Защищено mTLS")
	c.button(195, c.height-43, 36, 30, "exit", "\ue7e8", "", rail, dim, c.exit)
}
func (c *canvas) heading(x, w int32, title, subtitle string) {
	c.bold(x, 93, w, 43, 29, ink, title)
	c.label(x, 137, w, 24, 15, muted, subtitle)
}
func (c *canvas) footer(x, w int32) {
	y := c.height - 65
	c.box(railWidth, y, c.width-railWidth+2, 66, 0, white)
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
	c.label(x+34, y, width, 65, 14, color, c.status)
}
func (c *canvas) sendPage(x, w int32) {
	if len(c.selection) > 0 {
		c.selectionPage(x, w)
		return
	}
	if c.peer == "" || c.session.pins.get(c.peer) == "" {
		c.heading(x, w, "Отправить", "Выберите получателя слева или добавьте устройство по QR-коду.")
		y := int32(181)
		h := c.height - 270
		c.box(x, y, w, h, 18, white)
		cx, cy := x+w/2, y+h/2-29
		c.box(cx-68, cy-93, 136, 136, 68, 0xeffaf6)
		c.box(cx-49, cy-74, 98, 98, 49, light)
		c.symbol(cx-45, cy-70, 90, 90, 42, sea, "\ue8b7")
		c.text(x+20, cy+56, w-40, 32, 20, 600, ink, "Готовы к обмену", "Segoe UI", win.DT_CENTER)
		c.labelCenter(x+10, cy+91, w-20, 25, 14, muted, "Файлы, папки, ссылки и текст между вашими устройствами")
		c.button(cx-113, cy+130, 226, 43, "pair", "\ue8a7", "Показать мой QR-код", sea, white, func() { c.nav(pagePair) })
		return
	}
	name := c.peer
	for _, p := range c.peers {
		if p.id == c.peer && p.name != "" {
			name = p.name
		}
	}
	c.heading(x, w-152, name, "Получатель   •   "+c.peer)
	c.button(x+w-144, 103, 144, 40, "probe", "\ue968", "Проверить", light, sea, func() { c.queue(job{cmd: "probe", id: c.peer}) })
	y := int32(181)
	h := c.height - 380
	c.box(x, y, w, h, 15, white)
	c.bold(x+20, y+11, w-380, 40, 16, ink, "Текст или ссылка до 64 КиБ")
	if !c.attachDraft {
		c.button(x+w-352, y+13, 166, 36, "pasteImage", "\ue8a5", "Фото из буфера", light, sea, c.sendClipboardImage)
	}
	c.button(x+w-179, y+13, 159, 36, "paste", "\ue77f", "Вставить текст", fog, sea, func() {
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
	c.field(c.edit, x+19, y+60, w-38, h-125)
	if c.attachDraft {
		c.button(x+19, y+h-54, 299, 40, "draft", "\ue73e", "С файлами или папкой", light, sea, c.toggleDraft)
		c.label(x+328, y+h-54, w-348, 40, 13, muted, "Выберите вложения ниже")
	} else {
		c.button(x+19, y+h-54, 299, 40, "draft", "\ue710", "Добавить к файлам или папке", fog, ink, c.toggleDraft)
		c.button(x+w-169, y+h-54, 150, 40, "send", "\ue724", "Отправить", sea, white, c.sendText)
	}
	y += h + 16
	bw := (w - 14) / 2
	for i, a := range []struct{ title, desc, icon string }{
		{"Файлы и фото", "Перетащите или выберите", "\ue8a5"},
		{"Папка", "Без упаковки в ZIP", "\ue8b7"},
	} {
		left := x + int32(i)*(bw+14)
		key := "attachment" + a.icon
		bg := white
		if key == c.hover {
			bg = light
		}
		c.box(left, y, bw, 94, 14, bg)
		tint := light
		if i == 1 {
			tint = 0xe4eeff
		}
		c.box(left+16, y+25, 44, 44, 12, tint)
		c.attachment(left+22, y+31, i == 1)
		if c.attachDraft {
			a.desc = "С содержимым редактора"
		}
		c.bold(left+75, y+17, bw-98, 31, 16, ink, a.title)
		c.label(left+75, y+46, bw-85, 25, 13, muted, a.desc)
		c.action(key, left, y, bw, 94, func() { c.chooseFiles(i == 1) })
	}
}
func (c *canvas) labelCenter(x, y, w, h, sz int32, color int, v string) {
	c.text(x, y, w, h, sz, 400, color, v, "Segoe UI", win.DT_CENTER)
}
func (c *canvas) pairPage(x, w int32) {
	c.heading(x, w, "Сопряжение", "Каждое устройство должно подтвердить ключ второго.")
	s := c.session
	y := int32(180)
	h := c.height - 265
	c.box(x, y, 245, h, 16, white)
	c.bold(x+15, y+9, 153, 30, 16, ink, "Мой QR-код")
	c.button(x+162, y+8, 69, 29, "fingerprint", "", "Ключ", fog, sea, func() {
		c.modal = true
		defer func() { c.modal = false }()
		win.MessageBox(c.h, wide(s.id+"\n\n"+s.fp[:32]+"\n"+s.fp[32:]), wide("Мой отпечаток SHA-256"), win.MB_OK)
	})
	size := min(int32(226), h-132)
	c.code(x+(245-size)/2, y+36, size)
	c.mono(x+16, y+h-91, 213, 26, muted, s.id)
	c.button(x+16, y+h-54, 213, 37, "copykey", "\ue8c8", "Скопировать SHA-256", light, sea, func() { c.note("Отпечаток скопирован", writeClip(s.fp)) })
	x += 261
	w -= 261
	c.box(x, y, w, h, 16, white)
	c.bold(x+17, y+11, w-34, 30, 16, ink, "Второе устройство")
	c.button(x+17, y+48, w-34, 40, "qr", "\ue8a7", "Загрузить QR из PNG или JPEG", fog, sea, c.importQR)
	title := "ID узла Tailscale"
	if s.local != nil {
		title = "Локальный IPv4"
	}
	c.label(x+17, y+94, w-34, 26, 14, muted, title)
	c.field(c.addr, x+17, y+121, w-34, 42)
	c.label(x+17, y+167, w-34, 26, 14, muted, "Отпечаток SHA-256 или код TailShare")
	c.field(c.key, x+17, y+190, w-34, 63)
	if c.peer != "" && s.pins.get(c.peer) != "" {
		c.button(x+17, y+258, w-34, 32, "revoke", "", "Отозвать доверие • "+c.peer, rose, red, c.revoke)
	}
	c.button(x+17, y+h-54, w-34, 37, "pin", "\ue72e", "Сверить и подтвердить", sea, white, c.pin)
}
func (c *canvas) networkPage(x, w int32) {
	c.heading(x, w, "Сеть", "Переключение завершает текущие передачи. Ключи сетей хранятся отдельно.")
	if c.session != nil {
		c.button(x+w-171, 93, 171, 39, "limits", "\ue713", "Ограничения", light, sea, c.openSettings)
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
