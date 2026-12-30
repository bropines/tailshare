package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/lan"
	"tailscale.com/ipn/ipnstate"
)

// The native frontends receive descriptions, never executable command lines.
// Only the backend translates validated, typed fields into in-process calls.
type toolField struct {
	Key      string `json:"key"`
	Type     string `json:"type"`
	Label    string `json:"label"`
	RU       string `json:"ru"`
	Default  string `json:"default"`
	Optional bool   `json:"optional"`
}
type toolSpec struct {
	ID        string      `json:"id"`
	Group     string      `json:"group"`
	GroupRU   string      `json:"groupRu"`
	Title     string      `json:"title"`
	RU        string      `json:"ru"`
	Help      string      `json:"help"`
	HelpRU    string      `json:"helpRu"`
	Fields    []toolField `json:"fields"`
	Confirm   bool        `json:"confirm"`
	Exclusive bool        `json:"exclusive"`
}

func textField(k, en, ru string) toolField   { return toolField{k, "text", en, ru, "", false} }
func switchField(k, en, ru string) toolField { return toolField{k, "bool", en, ru, "false", true} }
func numberField(k, en, ru, value string) toolField {
	return toolField{k, "number", en, ru, value, false}
}
func nativeTools(manual bool) []toolSpec {
	var all []toolSpec
	var group, local string
	add := func(id, en, ru, help, desc string, exclusive bool, fields ...toolField) {
		if !quicAvailable && len(fields) > 0 && fields[len(fields)-1].Key == "quic" {
			fields = fields[:len(fields)-1]
		}
		all = append(all, toolSpec{id, group, local, en, ru, help, desc, append([]toolField{}, fields...), true, exclusive})
	}
	peer := toolField{"peer", "peer", "Paired device", "Сопряжённое устройство", "", false}
	file := toolField{"file", "file", "File", "Файл", "", false}
	folder := toolField{"folder", "folder", "Folder", "Папка", "", false}
	ip := toolField{"ip", "ip", "LAN IPv4 address", "Локальный IPv4", "", false}
	group, local = "Nearby", "Рядом"
	add("guest", "One-time guest download", "Разовая гостевая ссылка", "Anyone on this subnet with the URL can download once. Verify the fingerprint before accepting. Never install the certificate. Expires in five minutes.", "Любой в подсети со ссылкой сможет скачать файл один раз. Сверьте отпечаток до подтверждения. Не устанавливайте сертификат. Срок начала скачивания — пять минут.", false, ip, file)
	if runtime.GOOS == "linux" {
		add("bluetooth", "Scan Bluetooth", "Поиск Bluetooth", "Scan for eight seconds. Beacons do not establish trust.", "Поиск восемь секунд. Маяк не подтверждает личность.", false)
		add("advertise", "Advertise Bluetooth", "Маяк Bluetooth", "Announce publicly for 30 seconds.", "Публичное объявление на 30 секунд.", false)
	}
	if runtime.GOOS != "darwin" {
		add("usb", "USB network addresses", "Адреса USB", "Choose the listed address in LAN settings.", "Выберите найденный адрес в настройках LAN.", false)
	}
	all = append(all, relayTools()...)
	all = append(all, aclTools()...)
	if manual {
		return all
	}
	group, local = "Sync", "Синхронизация"
	limit := numberField("limit", "Incoming limit, MiB", "Лимит приёма, МиБ", "1024")
	ac := switchField("ac", "External power only", "Только при внешнем питании")
	network := toolField{"network", "text", "Network UUID (Windows, Linux)", "UUID сети (Windows, Linux)", "", true}
	share := textField("share", "Shared name", "Общее имя")
	add("sync-push", "Send changes", "Отправить изменения", "Includes hidden files. Preview first. Does not propagate deletions.", "Включает скрытые файлы. Сначала проверьте список. Удаления не передаются.", false, peer, folder, toolField{"dry", "bool", "Preview only", "Только проверка", "true", true}, switchField("full", "Resend everything", "Передать всё"), ac, network)
	add("sync-exchange", "Two-way exchange", "Двусторонний обмен", "Use dedicated backed-up folders. Choose receive first on one device and wait for “listening”. Local edits may be replaced. Both peers must allow deletions.", "Используйте отдельные папки с резервными копиями. На одном устройстве выберите приём первым и дождитесь «Готово к приёму». Локальные файлы могут измениться. Удаление требует согласия обеих сторон.", true, peer, folder, share, limit, switchField("listen", "Receive first", "Сначала принять"), switchField("delete", "Move deletions to trash", "Переносить удалённые в корзину"), ac, network)
	add("sync-inbox", "Receive one folder", "Принять одну папку", "Accept one batch from the selected peer to the inbox.", "Принять одну отправку от выбранного устройства во входящие.", true, peer, limit)
	add("sync-history", "History and trash", "История и корзина", "List local version IDs for a synced folder.", "Показать локальные версии для выбранной папки.", false, folder)
	add("sync-restore", "Restore version", "Восстановить версию", "Replaces the current file in this folder.", "Заменяет текущий файл в этой папке.", false, folder, textField("version", "Version ID", "ID версии"))
	group, local = "Outbox", "Очередь"
	id := textField("id", "Job ID", "ID задания")
	name := textField("name", "Group name", "Имя группы")
	at := toolField{"at", "text", "Send after (RFC 3339)", "Не раньше (RFC 3339)", "", true}
	add("outbox-list", "Jobs and groups", "Задания и группы", "Review scheduled files and IDs.", "Список заданий, файлов и идентификаторов.", false)
	add("outbox-add", "Queue file", "Поставить файл в очередь", "Keep the source file unchanged. Run the queue when ready.", "Не меняйте исходный файл. Запустите очередь для отправки.", false, peer, file, at)
	add("outbox-group", "Create or replace group", "Создать или заменить группу", "The selected device and up to 31 more paired IDs. Existing jobs keep their recipients.", "Выбранное устройство и ещё до 31 сопряжённого ID. Существующие задания сохранят адресатов.", false, name, peer, toolField{"members", "text", "More IDs, comma separated", "Ещё ID через запятую", "", true})
	add("outbox-broadcast", "Queue for group", "Добавить для группы", "Adds one job per member. Review the group first.", "По одному заданию на участника. Сначала проверьте группу.", false, name, file, at)
	add("outbox-ungroup", "Remove group", "Удалить группу", "Existing jobs remain in the queue.", "Задания останутся в очереди.", false, name)
	add("outbox-run", "Send due jobs", "Отправить по расписанию", "Runs one pass. Stages a temporary verified copy.", "Один проход по очереди. Создаёт временную проверенную копию.", false)
	add("outbox-retry", "Retry job", "Повторить задание", "Check with the recipient first to avoid duplicates.", "Сначала уточните у получателя, пришёл ли файл.", false, id)
	add("outbox-remove", "Remove job", "Удалить задание", "Keeps the original file.", "Исходный файл сохранится.", false, id)
	group, local = "Acceptance rules", "Правила приёма"
	rule := textField("id", "Rule ID", "ID правила")
	add("rules-create", "New rule", "Новое правило", "Allows automatic acceptance for this peer only during an explicit rule run.", "Разрешает приём от выбранного устройства только при явном запуске правила.", false, peer, limit, numberField("ttl", "Lifetime, minutes", "Срок, минут", "15"), numberField("count", "Uses (1–100)", "Применений (1–100)", "1"), switchField("image", "Images instead of files", "Изображения вместо файлов"))
	add("rules-list", "List rules", "Показать правила", "Review peer IDs, limits and expiry.", "Устройства, лимиты и срок действия.", false)
	add("rules-run", "Wait for one file", "Ожидать один файл", "Accept one matching offer without a second prompt.", "Принять одну подходящую передачу без повторного запроса.", true, rule)
	add("rules-remove", "Revoke rule", "Отозвать правило", "Stops future use.", "Запретить дальнейшее использование.", false, rule)
	group, local = "Transport", "Транспорт"
	add("probe", "Check connection", "Проверить соединение", "Authenticated handshake only. No user file is sent.", "Проверка соединения с проверкой ключей без передачи файла.", false, peer, switchField("quic", "Try QUIC", "Пробовать QUIC"))
	add("stream", "Send as stream", "Отправить потоком", "For a compatible streaming receiver. Interrupted streams cannot resume.", "Для совместимого потокового приёмника. Докачка потока недоступна.", false, peer, file, switchField("quic", "Try QUIC", "Пробовать QUIC"))
	group, local = "Clipboard", "Буфер обмена"
	add("clip-capture", "Capture text", "Запомнить текст", "Capture once for this session only (10 entries).", "Один раз прочитать текст в историю сеанса (10 записей).", false)
	add("clip-list", "Show history", "Показать историю", "Displays captured text on this screen.", "Покажет сохранённый текст на экране.", false)
	idx := numberField("index", "Entry (1–10)", "Запись (1–10)", "1")
	add("clip-view", "Read full entry", "Прочитать запись целиком", "Review before sending.", "Проверьте текст перед отправкой.", false, idx)
	add("clip-copy", "Copy entry", "Скопировать запись", "Replaces your current clipboard.", "Заменит содержимое буфера обмена.", false, idx)
	add("clip-send", "Send entry", "Отправить запись", "Review the selected entry before sending.", "Проверьте выбранную запись перед отправкой.", false, peer, idx)
	add("clip-clear", "Clear history", "Очистить историю", "Clears only this session’s list.", "Очищает только список этого сеанса.", false)
	return all
}

type toolAPI struct {
	localAPI
	n network
}

func (a toolAPI) Status(ctx context.Context) (*ipnstate.Status, error) { return a.n.status(ctx) }

func validateTool(s *guiSession, c uiCommand) (toolSpec, error) {
	if !c.Accepted {
		return toolSpec{}, errUsage
	}
	for _, t := range nativeTools(s.local != nil) {
		if t.ID != c.Value {
			continue
		}
		allowed := map[string]bool{}
		for _, f := range t.Fields {
			allowed[f.Key] = true
			v := c.Options[f.Key]
			if v == "" && f.Optional {
				continue
			}
			if strings.TrimSpace(v) == "" || len(v) > 4096 || strings.ContainsAny(v, "\r\n\x00") {
				return toolSpec{}, fmt.Errorf("invalid %s", f.Key)
			}
			switch f.Type {
			case "peer":
				if !validPin(c.FP) || s.pins.get(v) != c.FP || strings.HasPrefix(v, "@") {
					return toolSpec{}, tailshare.ErrUntrusted
				}
			case "folder", "file":
				if !filepath.IsAbs(v) {
					return toolSpec{}, errUsage
				}
				if hostValidate != nil {
					if err := hostValidate([]string{v}); err != nil {
						return toolSpec{}, err
					}
				}
			case "number":
				n, err := strconv.ParseUint(v, 10, 40)
				if err != nil || n == 0 || f.Key == "limit" && n > 1<<20 {
					return toolSpec{}, errUsage
				}
			case "bool":
				if v != "true" && v != "false" {
					return toolSpec{}, errUsage
				}
			}
		}
		for k := range c.Options {
			if !allowed[k] {
				return toolSpec{}, errUsage
			}
		}
		return t, nil
	}
	return toolSpec{}, errUsage
}

func executeTool(ctx context.Context, s *guiSession, c uiCommand, clips *clipRing, out io.Writer) error {
	o := c.Options
	key := c.Value
	if key == "acl-device" {
		return setDeviceACL(s, c, out)
	}
	if strings.HasPrefix(key, "acl-") {
		return aclOperation(s.dir, strings.TrimPrefix(key, "acl-"), o["file"], o["sha256"], out)
	}
	if strings.HasPrefix(key, "relay-") {
		return executeRelay(ctx, c, out)
	}
	api := toolAPI{s.network.api, s.network}
	peer := o["peer"]
	if peer != "" {
		pins, err := openPins(s.dir)
		if err != nil || pins.get(peer) != c.FP {
			return tailshare.ErrUntrusted
		}
	}
	flag := func(k string) bool { return o[k] == "true" }
	limit, _ := strconv.ParseUint(o["limit"], 10, 40)
	maxBytes := strconv.FormatUint(limit<<20, 10)
	switch key {
	case "usb", "bluetooth", "advertise":
		return nearbyCommand(ctx, []string{key}, out, bluezSession, usbAddresses, nil)
	case "guest":
		a, err := lan.Open(o["ip"])
		if err != nil {
			return err
		}
		f, st, err := openChecked(o["file"], nil)
		if err != nil {
			return err
		}
		defer f.Close()
		return guestServe(ctx, o["ip"], a, f, st, out, true)
	case "probe", "stream":
		cmd := "probe"
		args := []string{"--peer", peer}
		if flag("quic") {
			args = append(args, "--quic")
		}
		if key == "stream" {
			cmd = "send"
			args = append(args, "stream", o["file"])
		}
		return oneShot(ctx, api, cmd, args, nil, out, out)
	case "clip-capture":
		v, err := readClip()
		if err != nil {
			return err
		}
		return clips.add(v)
	case "clip-list":
		enc := json.NewEncoder(out)
		for i, v := range clips {
			if v == "" {
				continue
			}
			r := []rune(v)
			preview := string(r[:min(len(r), 256)])
			if len(r) > 256 {
				preview += "…"
			}
			if err := enc.Encode(map[string]any{"index": i + 1, "preview": preview, "bytes": len(v)}); err != nil {
				return err
			}
		}
		return nil
	case "clip-view":
		i, _ := strconv.Atoi(o["index"])
		if i < 1 || i > len(clips) || clips[i-1] == "" {
			return errUsage
		}
		_, err := io.WriteString(out, clips[i-1])
		return err
	case "clip-clear":
		*clips = clipRing{}
		return nil
	case "clip-send", "clip-copy":
		i, _ := strconv.Atoi(o["index"])
		if i < 1 || i > len(clips) || clips[i-1] == "" {
			return errUsage
		}
		text := clips[i-1]
		if key == "clip-copy" {
			return writeClip(text)
		}
		return oneShot(ctx, api, "send", []string{"--peer", peer, clipKind(text), "-"}, strings.NewReader(text), out, out)
	}
	op := strings.SplitN(key, "-", 2)
	if len(op) != 2 {
		return errUsage
	}
	args := []string{op[1]}
	out = nativeOutput{out, c.Lang}
	switch op[0] {
	case "outbox":
		switch op[1] {
		case "group":
			args = append(args, o["name"], peer)
			if o["members"] != "" {
				for _, id := range strings.Split(o["members"], ",") {
					id = strings.TrimSpace(id)
					if s.pins.get(id) == "" {
						return tailshare.ErrUntrusted
					}
					args = append(args, id)
				}
			}
		case "ungroup":
			args = append(args, o["name"])
		case "add", "broadcast":
			if op[1] == "broadcast" {
				peer = "@" + o["name"]
				args[0] = "add"
			}
			if o["at"] != "" {
				args = append(args, "--at", o["at"])
			}
			args = append(args, peer, o["file"])
		case "remove", "retry":
			args = append(args, o["id"])
		}
		return outboxCLI(ctx, api, args, out)
	case "rules":
		switch op[1] {
		case "create":
			kind := "file"
			if flag("image") {
				kind = "image"
			}
			args = append(args, "--peer", peer, "--accept", "--kind", kind, "--max-bytes", maxBytes, "--count", o["count"], "--ttl", o["ttl"]+"m")
		case "run", "remove":
			args = append(args, o["id"])
		}
		return rulesCLI(ctx, api, args, out, out)
	case "sync":
		switch op[1] {
		case "inbox":
			return syncCLI(ctx, api, append(args, "--peer", peer, "--accept", "--max-bytes", maxBytes), out, out)
		case "restore":
			args = append(args, "--version", o["version"])
		case "push", "exchange":
			args = append(args, "--peer", peer)
			if flag("ac") {
				args = append(args, "--ac")
			}
			if o["network"] != "" {
				args = append(args, "--network", o["network"])
			}
			if op[1] == "exchange" {
				args = append(args, "--share", o["share"], "--accept", "--max-bytes", maxBytes)
				if flag("listen") {
					args = append(args, "--listen")
				}
				if flag("delete") {
					args = append(args, "--delete")
				}
			} else {
				if flag("full") {
					args = append(args, "--full")
				}
				if o["dry"] != "false" {
					args = append(args, "--dry-run")
				}
			}
		}
		return syncCLI(ctx, api, append(args, o["folder"]), out, out)
	}
	return errUsage
}

type toolWriter struct {
	ctx    context.Context
	events chan uiMsg
	id     string
	left   int
}

func (w *toolWriter) Write(b []byte) (int, error) {
	n := len(b)
	if n > w.left {
		return 0, errors.New("output exceeds 1 MiB")
	}
	w.left -= n
	for sent := 0; sent < n; {
		end := min(sent+32*1024, n)
		for end < n && end > sent && !utf8.RuneStart(b[end]) {
			end--
		}
		if end == sent {
			return sent, errors.New("invalid UTF-8 output")
		}
		select {
		case w.events <- uiMsg{"type": "tool", "id": w.id, "action": "output", "value": string(b[sent:end])}:
			sent = end
		case <-w.ctx.Done():
			return sent, w.ctx.Err()
		}
	}
	return n, nil
}

type activeTool struct {
	events    chan uiMsg
	stop      context.CancelFunc
	exclusive bool
	ip        string
}

func runTool(parent context.Context, s *guiSession, c uiCommand, spec toolSpec, clips *clipRing, workers interface{ Go(func()) }) activeTool {
	timeout := 2 * time.Hour
	if c.Value == "rules-run" {
		timeout = 24 * time.Hour
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	ch := make(chan uiMsg, 8)
	workers.Go(func() {
		defer cancel()
		err := executeTool(ctx, s, c, clips, &toolWriter{ctx, ch, c.Value, 1 << 20})
		m := uiMsg{"type": "tool", "action": "done", "id": c.Value, "value": ""}
		if err != nil {
			m["action"] = "error"
			m["value"] = err.Error()
		}
		select {
		case ch <- m:
		case <-parent.Done():
		}
	})
	return activeTool{ch, cancel, spec.Exclusive, s.ip}
}
