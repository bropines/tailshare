#!/usr/bin/python3
"""Native Linux shell for the TailShare companion. Only stdio connects the two."""
import base64
import json
from pathlib import Path
import queue
import re
import stat
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import urlsplit
import unicodedata

import gi
gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Gtk, GObject, Pango

HERE = Path(__file__).resolve().parent
APP = "io.github.bropines.TailShare"
KINDS = {"batch": "Набор файлов", "file": "Файл", "image": "Изображение", "link": "Ссылка", "text": "Текст"}
PIN = re.compile("[0-9a-f]{64}")
V = Gtk.Orientation.VERTICAL


def plain(value):
    return "".join(c if unicodedata.category(c) not in ("Cc", "Cf") else " " for c in value)


LINK_SCHEMES = {"https", "http", "tg", "spotify", "discord", "steam", "zoommtg"}


def link_scheme(value):
    if len(value.encode()) > 16384 or any(c in value for c in '\\"<>') or plain(value) != value or any(c.isspace() for c in value):
        return None
    try:
        parts = urlsplit(value)
        if parts.scheme in LINK_SCHEMES and parts.hostname and parts.username is None and parts.port != 0:
            return parts.scheme
    except ValueError:
        pass
    return None


def preference(scheme, app_id=None):
    """Keep local choices in this app. Never run a command from this file."""
    path = Path(GLib.get_user_config_dir()) / APP / ("open-" + scheme)
    if app_id is None:
        try:
            return path.read_text()
        except (OSError, UnicodeError):
            return ""
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    file = Gio.File.new_for_path(str(path))
    file.replace_contents(app_id.encode(), None, False,
                          Gio.FileCreateFlags.PRIVATE | Gio.FileCreateFlags.REPLACE_DESTINATION, None)


# Display hints only. The suffix never grants permission to run or open data.
FILE_LABELS = {
    suffix: label
    for label, extensions in (
        ("Контакты", "vcf vcard"),
        ("Календарь", "ics ifb vcs"),
        ("Аудио", "aac aiff flac m4a mp3 oga ogg opus wav wma"),
        ("Видео", "3gp avi m4v mkv mov mp4 mpeg mpg webm wmv"),
        ("Геоданные", "geojson gpx kml kmz"),
        ("Заметка", "md markdown org rst txt"),
    )
    for suffix in extensions.split()
}


def file_hint(name):
    label = FILE_LABELS.get(Path(name).suffix[1:].lower())
    return f"{label} · " if label else ""


def local_paths(files):
    paths = []
    if not 1 <= len(files) <= 4096:
        raise ValueError()
    for file in files:
        path = file.get_path()
        if (not path or not file.is_native() or file.get_uri_scheme() != "file"
                or urlsplit(file.get_uri()).netloc or not Path(path).is_absolute()
                or not path.isprintable() or path == "/"):
            raise ValueError()
        paths.append(path)
    if len(set(paths)) != len(paths) or len(json.dumps(paths, ensure_ascii=False).encode()) > 500 << 10:
        raise ValueError()
    return paths


def selection_info(paths):
    snapshot = []
    for path in paths:
        p = Path(path)
        info = p.lstat()
        if not (stat.S_ISDIR(info.st_mode) or stat.S_ISREG(info.st_mode)) or p.resolve(strict=True) != p:
            raise ValueError()
        snapshot.append((stat.S_ISDIR(info.st_mode), info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns))
    return snapshot


def command_frame(cmd, **fields):
    return json.dumps({"cmd": cmd, **fields}, ensure_ascii=False).encode() + b"\n"


def title_of(event):
    title = event.get("name") or KINDS.get(event.get("kind"), "Передача")
    if event.get("kind") == "batch" and event.get("count"):
        title = f"Набор файлов · {event['count']} шт."
    return plain(title)


def progress_text(event, stalled=False):
    if event.get("type") == "started":
        return "Подготовка или ожидание подтверждения"
    if event.get("total", 0) <= 0:
        return "Ожидание подтверждения" if event.get("outgoing") else "Приём…"
    if event["done"] >= event["total"]:
        return "Ожидание подтверждения доставки…" if event.get("outgoing") else "Проверка и сохранение…"
    text = f"{GLib.format_size(event['done'])} из {GLib.format_size(event['total'])}"
    if stalled:
        return text + " · Ожидание данных…"
    if event.get("speed", 0) > 0:
        text += " · " + GLib.format_size(event["speed"]) + "/с"
    if event.get("eta", 0) > 0:
        m, s = divmod(event["eta"], 60)
        h, m = divmod(m, 60)
        eta = f"{h}:{m:02d}:{s:02d}" if h else f"{m}:{s:02d}"
        text += " · осталось " + eta
    return text


def fp_display(fp):
    return " ".join(fp[i:i + 8] for i in range(0, len(fp), 8))


def button(fn, label=None, icon=None, tip=None, style=None):
    btn = Gtk.Button(valign=Gtk.Align.CENTER)
    if label:
        btn.set_label(label)
    if icon:
        btn.set_icon_name(icon)
    if tip:
        btn.set_tooltip_text(tip)
    if style:
        btn.add_css_class(style)
    btn.connect("clicked", lambda _: fn())
    return btn


def row(title, subtitle="", icon=None):
    item = Adw.ActionRow(use_markup=False, title=plain(title), subtitle=plain(subtitle))
    if icon:
        item.add_prefix(Gtk.Image(icon_name=icon))
    return item


class TransferRow(Adw.PreferencesRow):
    """The last byte is not a delivery receipt."""

    def __init__(self, cancel):
        super().__init__(use_markup=False)
        box = Gtk.Box(spacing=12, margin_start=16, margin_end=12, margin_top=12, margin_bottom=12)
        self.set_child(box)
        details = Gtk.Box(orientation=V, spacing=5, hexpand=True)
        box.append(details)
        self.name = Gtk.Label(xalign=0, ellipsize=Pango.EllipsizeMode.MIDDLE)
        details.append(self.name)
        self.bar = Gtk.ProgressBar()
        details.append(self.bar)
        self.detail = Gtk.Label(xalign=0, wrap=True, wrap_mode=Pango.WrapMode.WORD_CHAR)
        self.detail.add_css_class("caption")
        details.append(self.detail)
        self.spinner = Gtk.Spinner()
        box.append(self.spinner)
        self.cancel = button(cancel, icon="process-stop-symbolic", tip="Отменить передачу", style="flat")
        box.append(self.cancel)

    def update(self, event):
        self.event = event
        name = title_of(event)
        if self.get_title() != name:
            self.set_title(name)
            self.name.set_label(name)
            self.name.set_tooltip_text(name)
            self.cancel.set_tooltip_text("Отменить передачу · " + name)
            self.bar.update_property([Gtk.AccessibleProperty.LABEL], [name])
        total, done = event.get("total", 0), event.get("done", 0)
        self.transferring = total > 0 and done < total
        self.bar.set_visible(self.transferring)
        if self.transferring:
            self.bar.set_fraction(done / total)
        self.spinner.set_visible(not self.transferring)
        self.spinner.set_spinning(not self.transferring)
        self.render()

    def render(self):
        event = self.event
        waiting = self.transferring and time.monotonic() - event["updated"] >= 15
        text = progress_text(event, waiting)
        if self.transferring:
            # Floor the percentage so the last incomplete block never shows 100%.
            text = f"{100 * event['done'] // event['total']}% · " + text
        hint = file_hint(event.get("name", "")) if event.get("kind") == "file" else ""
        self.detail.set_label(hint + plain(event.get("peer", "")) + " · " + text)


class Bridge:
    """A bounded command queue keeps large clipboard writes off the main loop."""
    def __init__(self, path, deliver):
        self.proc = subprocess.Popen([str(path), "ui"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        self.pipe = queue.Queue(64)
        self.closed = False
        self.deliver = deliver
        threading.Thread(target=self.read, daemon=True).start()
        threading.Thread(target=self.write, daemon=True).start()

    def post(self, cmd, **fields):
        if self.closed:
            return False
        try:
            frame = command_frame(cmd, **fields)
            if len(frame) > 512 << 10:
                return False
            self.pipe.put_nowait(frame)
            return True
        except (queue.Full, UnicodeError):
            return False

    def write(self):
        try:
            while not self.closed:
                msg = self.pipe.get()
                if not msg or self.closed:
                    break
                self.proc.stdin.write(msg)
                self.proc.stdin.flush()
        except OSError:
            pass
        finally:
            try:
                self.proc.stdin.write(b'{"cmd":"quit"}\n')
                self.proc.stdin.close()
            except OSError:
                pass

    def read(self):
        try:
            for line in self.proc.stdout:
                event = json.loads(line)
                if self.closed:
                    break
                GLib.idle_add(self.dispatch, event)
        except (OSError, ValueError):
            pass
        finally:
            self.proc.stdout.close()
            if not self.closed:
                GLib.idle_add(self.dispatch, {"type": "closed"})

    def dispatch(self, event):
        if not self.closed:
            self.deliver(event)
        return GLib.SOURCE_REMOVE

    def close(self):
        self.closed = True
        try:
            self.pipe.put_nowait(None)
        except queue.Full:
            pass
        try:
            self.proc.wait(timeout=1)
        except subprocess.TimeoutExpired:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=1)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()


class Window(Adw.ApplicationWindow):
    def __init__(self, app, backend):
        super().__init__(application=app, title="TailShare", default_width=820, default_height=710)
        self.generation = 0
        self.bridge = None
        self.session = None
        self.peers = []
        self.reselect = False
        self.pending = {}
        self.history = []
        self.progress = {}
        self.progress_timer = None
        self.outgoing = {}
        self.staged = {}
        self.addresses = []
        self.stack = Adw.ViewStack()
        self.overlay = Adw.ToastOverlay()
        self.set_content(self.overlay)
        shell = Adw.ToolbarView(content=self.stack)
        self.overlay.set_child(shell)
        title = Adw.ViewSwitcherTitle(stack=self.stack, title="TailShare")
        header = Adw.HeaderBar(title_widget=title)
        header.pack_start(button(self.refresh, icon="view-refresh-symbolic",
                                 tip="Обновить устройства и сети (Ctrl+R)", style="flat"))
        shell.add_top_bar(header)
        bar = Adw.ViewSwitcherBar(stack=self.stack)
        title.bind_property("title-visible", bar, "reveal", GObject.BindingFlags.SYNC_CREATE)
        shell.add_bottom_bar(bar)
        self.send_ui()
        self.inbox_page, inbox = self.page("inbox", "Входящие", "folder-download-symbolic")
        self.empty = Adw.StatusPage(title="Пока нет передач", icon_name="folder-download-symbolic",
                                    description="Здесь появятся запросы от доверенных устройств.")
        inbox.append(self.empty)
        self.inbox = Gtk.Box(orientation=V, spacing=12)
        inbox.append(self.inbox)
        self.pair_ui()
        self.network_ui()
        self.connect("close-request", self.close_bridge)
        self.disconnected()
        try:
            self.bridge = Bridge(backend, self.event)
            self.connect_to("")
        except OSError:
            self.connection.set_subtitle("Не удалось запустить локальный модуль TailShare")
            self.stack.set_visible_child_name("network")

    def page(self, name, title, icon):
        box = Gtk.Box(orientation=V, spacing=22, margin_top=24, margin_bottom=24,
                      margin_start=16, margin_end=16)
        clamp = Adw.Clamp(maximum_size=680, tightening_threshold=490, child=box)
        scroll = Gtk.ScrolledWindow(child=clamp, hscrollbar_policy=Gtk.PolicyType.NEVER)
        return self.stack.add_titled_with_icon(scroll, name, title, icon), box

    def send_ui(self):
        _, page = self.page("send", "Передача", "mail-send-symbolic")
        group = Adw.PreferencesGroup(title="Получатель")
        self.target = Adw.ComboRow(title="Устройство", use_subtitle=True)
        self.target.add_prefix(Gtk.Image(icon_name="computer-symbolic"))
        self.target.connect("notify::selected", self.selected)
        self.manage = button(self.manage_peer, icon="security-high-symbolic", tip="Сопряжение и доверие", style="flat")
        group.set_header_suffix(self.manage)
        group.add(self.target)
        page.append(group)
        self.selection = None
        self.selection_group = Adw.PreferencesGroup(visible=False)
        self.selection_row = row("Из «Файлов»", icon="folder-symbolic")
        self.selection_row.add_suffix(button(self.discard_selection, icon="window-close-symbolic",
                                             tip="Сбросить выбор", style="flat"))
        self.selection_row.add_suffix(button(self.review_selection, label="Проверить…",
                                             style="suggested-action"))
        self.selection_group.add(self.selection_row)
        page.append(self.selection_group)
        self.compose = Gtk.Box(orientation=V, spacing=22)
        page.append(self.compose)
        files = Adw.PreferencesGroup(title="Файлы")
        for folder, title, icon, desc in [
            (False, "Файлы и фотографии", "mail-attachment-symbolic", "Одно подтверждение для всей подборки"),
            (True, "Папка", "folder-symbolic", "С вложенными файлами, без архива"),
        ]:
            item = row(title, desc, icon)
            choose = button(lambda f=folder: self.files(f), icon="go-next-symbolic", tip="Выбрать", style="flat")
            item.add_suffix(choose)
            item.set_activatable_widget(choose)
            files.add(item)
        clipboard = row("Изображение из буфера", "Проверить и отправить в PNG", "edit-paste-symbolic")
        preview = button(self.paste_image, icon="go-next-symbolic", tip="Посмотреть", style="flat")
        clipboard.add_suffix(preview)
        clipboard.set_activatable_widget(preview)
        files.add(clipboard)
        self.compose.append(files)
        message = Adw.PreferencesGroup(title="Сообщение")
        message.set_header_suffix(button(self.paste, label="Вставить из буфера", style="flat"))
        self.text = Gtk.TextView(wrap_mode=Gtk.WrapMode.WORD_CHAR, left_margin=14, right_margin=14,
                                 top_margin=12, bottom_margin=12, accepts_tab=False)
        self.text.get_buffer().connect("changed", self.changed)
        area = Gtk.ScrolledWindow(child=self.text, min_content_height=110)
        area.add_css_class("card")
        message.add(area)
        self.compose.append(message)
        controls = Gtk.Box(spacing=10)
        self.link = Gtk.CheckButton(label="Ссылка", hexpand=True)
        controls.append(self.link)
        self.send = button(self.send_text, label="Отправить", style="suggested-action")
        self.send.add_css_class("pill")
        self.send.set_sensitive(False)
        controls.append(self.send)
        self.compose.append(controls)
        self.attach = Gtk.Box(spacing=10, homogeneous=True, sensitive=False)
        self.attach.append(button(lambda: self.files(False, with_message=True), label="С файлами…"))
        self.attach.append(button(lambda: self.files(True, with_message=True), label="С папкой…"))
        self.compose.append(self.attach)
        self.transfer = row("Исходящие передачи")
        self.transfer.add_suffix(button(lambda: self.post("cancel"), label="Отменить все"))
        transfers = Adw.PreferencesGroup()
        transfers.add(self.transfer)
        self.transfers = transfers
        page.insert_child_after(transfers, group)
        self.transfer.set_visible(False)

    def pair_ui(self):
        _, page = self.page("pair", "Сопряжение", "security-high-symbolic")
        self.identity = Adw.PreferencesGroup(title="Это устройство")
        self.qr = Gtk.Picture(height_request=240, width_request=240, halign=Gtk.Align.CENTER,
                              alternative_text="QR-код для сопряжения")
        self.identity.add(self.qr)
        self.qr.set_margin_top(12)
        self.self_row = row("Идентификатор")
        self.self_row.add_suffix(button(lambda: self.copy(self.session["fp"]), icon="edit-copy-symbolic",
                                        tip="Скопировать отпечаток", style="flat"))
        self.identity.add(self.self_row)
        page.append(self.identity)
        self.pair = Adw.PreferencesGroup(title="Другое устройство",
            description="Сверьте отпечатки на обоих экранах. Для обмена добавьте доверие с обеих сторон.")
        page.append(self.pair)
        load = row("QR-код", "Открыть изображение для проверки", "image-x-generic-symbolic")
        pick = button(self.scan, icon="document-open-symbolic", tip="Открыть изображение QR-кода", style="flat")
        load.add_suffix(pick)
        load.set_activatable_widget(pick)
        self.pair.add(load)
        self.peer_id = Adw.EntryRow(title="ID устройства или lan:IPv4")
        self.pin = Adw.EntryRow(title="Отпечаток SHA-256 или код TailShare")
        self.pair.add(self.peer_id)
        self.pair.add(self.pin)
        self.trust = button(self.review, label="Проверить и добавить", style="suggested-action")
        self.unpin = button(self.forget, label="Отозвать доверие", style="destructive-action")
        actions = Gtk.Box(orientation=V, spacing=8, halign=Gtk.Align.CENTER, margin_top=16)
        for btn in (self.trust, self.unpin):
            btn.add_css_class("pill")
            actions.append(btn)
        self.pair.add(actions)
        self.pair_actions = actions

    def network_ui(self):
        _, page = self.page("network", "Сеть", "network-wired-symbolic")
        group = Adw.PreferencesGroup(title="Подключение")
        self.connection = row("TailShare", icon="network-wired-symbolic")
        group.add(self.connection)
        tail = row("Tailscale", "Через установленную службу", "network-vpn-symbolic")
        tail.add_suffix(button(lambda: self.switch(""), label="Подключить"))
        group.add(tail)
        page.append(group)
        self.lan = Adw.PreferencesGroup(title="Локальная сеть",
            description="Выберите частный IPv4-адрес. Устройства в подсети смогут узнать имя и отпечаток LAN. "
                        "Используются TCP 28116 и UDP 28117.")
        page.append(self.lan)
        limits = Adw.PreferencesGroup(title="Лимиты профиля",
            description="На все исходящие файлы вместе. 0 снимает ограничение скорости.")
        self.quota = Adw.SpinRow.new_with_range(1, 8 << 20, 1)
        self.quota.set_title("Входящие, МиБ")
        self.rate = Adw.SpinRow.new_with_range(0, 1 << 30, 64)
        self.rate.set_title("Отправка, КиБ/с")
        limits.add(self.quota)
        limits.add(self.rate)
        limits.set_header_suffix(button(self.apply_limits, label="Применить…"))
        page.append(limits)
        self.limits = limits
        note = Gtk.Label(label="Во время приёма оставьте приложение открытым.", wrap=True)
        note.add_css_class("dim-label")
        page.append(note)

    def apply_limits(self):
        quota, rate = int(self.quota.get_value()), int(self.rate.get_value())
        if 0 < rate < 64:
            self.toast("Минимальная скорость — 64 КиБ/с")
            return
        self.confirm("Изменить лимиты?", "Для применения потребуется переподключение. "
                     "Текущие передачи прервутся, черновик и история сеанса будут очищены.",
                     "Применить", lambda: self.post("settings", quota=quota << 20, rate=rate << 10))

    def close_bridge(self, *_):
        self.stop_timer()
        if self.bridge:
            self.bridge.close()
            self.bridge = None
        self.cleanup_images()
        return False

    def toast(self, text):
        self.overlay.add_toast(Adw.Toast(title=GLib.markup_escape_text(plain(text)[:300]), timeout=4))

    def post(self, cmd, **fields):
        if not self.bridge or not self.bridge.post(cmd, **fields):
            self.toast("Не удалось поставить команду в очередь. Проверьте размер данных и подключение.")
            return False
        return True

    def disconnected(self):
        self.generation += 1
        self.session = None
        self.self_row.set_title("Идентификатор")
        self.self_row.set_subtitle("")
        self.link.set_active(False)
        self.text.get_buffer().set_text("")
        self.limits.set_sensitive(False)
        for item in self.outgoing.values():
            self.transfers.remove(item)
        self.outgoing.clear()
        self.stop_timer()
        self.pending.clear()
        self.history.clear()
        self.redraw_inbox()
        self.clear_pair()
        self.qr.set_paintable(None)
        self.identity.set_sensitive(False)
        self.pair.set_sensitive(False)
        self.connection.set_subtitle("Нет соединения")
        self.transfer.set_visible(False)
        self.set_peers([])
        # A cold launch can stage files before the initial ready event.
        self.reselect = self.selection is not None

    def clear_pair(self):
        self.peer_id.set_text("")
        self.pin.set_text("")
        self.unpin.set_visible(False)

    def connect_to(self, ip):
        self.disconnected()
        self.connection.set_subtitle("Подключение…")
        self.post("connect", ip=ip)

    def switch(self, ip):
        if self.session:
            self.confirm("Сменить сеть?", "Текущие передачи прервутся. У каждой сети свои настройки доверия.",
                         "Переключить", lambda: self.connect_to(ip))
        else:
            self.connect_to(ip)

    def refresh(self):
        self.post("interfaces")
        if self.session:
            self.post("peers")

    def confirm(self, title, details, yes, fn, preview=None):
        version = self.generation
        dialog = Adw.AlertDialog(heading=title, body=details, body_use_markup=False)
        if preview is not None:
            label = Gtk.Label(label=preview, selectable=True, wrap=True,
                              wrap_mode=Pango.WrapMode.WORD_CHAR, max_width_chars=42, xalign=0)
            dialog.set_extra_child(Gtk.ScrolledWindow(child=label, max_content_height=180,
                                                       propagate_natural_height=True,
                                                       hscrollbar_policy=Gtk.PolicyType.NEVER))
        dialog.add_response("no", "Отмена")
        dialog.add_response("yes", yes)
        dialog.set_default_response("no")
        dialog.set_close_response("no")
        dialog.connect("response", lambda _, r: fn() if r == "yes" and version == self.generation else None)
        dialog.present(self)

    def set_peers(self, peers):
        old = self.current()
        self.peers = peers
        labels = []
        for p in peers:
            label = plain(p["name"] or p["id"])
            if label != p["id"]:
                label += " · " + plain(p["id"])
            if not p["trusted"]:
                label += " · Требуется сопряжение"
            elif not p["online"]:
                label += " · Не в сети"
            labels.append(label)
        idx = next((i for i, p in enumerate(peers)
                    if old and p["id"] == old["id"] and p.get("fp") == old.get("fp")), None)
        stale = bool(self.reselect or (old and idx is None))
        if old and idx is None:
            self.text.get_buffer().set_text("")
        if stale:
            # Adw.ComboRow ignores INVALID_LIST_POSITION when populated.
            # Keep its forced first item empty until an explicit selection.
            labels.insert(0, "Выберите получателя")
            self.peers = [{}] + peers
        self.target.set_model(Gtk.StringList.new(labels or ["Устройства не найдены" if self.session else "Нет подключения"]))
        self.target.set_selected(0 if stale else (idx or 0))
        self.reselect = stale
        self.target.set_sensitive(bool(peers))
        self.selected()

    def current(self):
        i = self.target.get_selected()
        return self.peers[i] if i < len(self.peers) else {}

    def recipient(self):
        p = self.current()
        if p.get("trusted") and PIN.fullmatch(p.get("fp", "")):
            return {"id": p["id"], "fp": p["fp"]}
        return None

    def selected(self, *_):
        if self.current():
            self.reselect = False
        self.compose.set_sensitive(bool(self.recipient()))
        self.manage.set_sensitive(bool(self.session))

    def manage_peer(self):
        self.clear_pair()
        p = self.current()
        if p:
            self.peer_id.set_text(p["id"])
            if p["trusted"]:
                self.pin.set_text(p["fp"])
                self.unpin.set_visible(True)
        self.stack.set_visible_child_name("pair")

    def review(self):
        fp, peer = self.pin.get_text().strip(), self.peer_id.get_text().strip()
        if fp.startswith("tailshare://"):
            self.post("decode", value=fp)
        else:
            self.confirm_pin(peer, fp.lower())

    def confirm_pin(self, peer, fp):
        if not PIN.fullmatch(fp) or not re.fullmatch(r"[a-zA-Z0-9._:-]{1,132}", peer):
            self.toast("Проверьте ID и полный отпечаток SHA-256")
            return
        def trust():
            self.peer_id.set_text(peer)
            self.pin.set_text(fp)
            self.post("pin", id=peer, fp=fp)
        self.confirm("Доверять устройству?", f"{peer}\n\nСверьте все группы цифр и букв на втором экране.\n\n{fp_display(fp)}",
                     "Доверять", trust)

    def forget(self):
        peer = self.peer_id.get_text().strip()
        if any(p and p["id"] == peer and p["trusted"] for p in self.peers):
            self.confirm("Отозвать доверие?", plain(peer), "Отозвать", lambda: self.post("unpin", id=peer))

    def copy(self, value):
        self.get_clipboard().set(value)
        self.toast("Скопировано")

    def paste(self):
        version, peer = self.generation, self.recipient()
        def received(clipboard, result):
            try:
                value = clipboard.read_text_finish(result)
                if version != self.generation or self.recipient() != peer:
                    return
                if value and len(value.encode()) <= 65536:
                    self.text.get_buffer().set_text(value)
                else:
                    self.toast("Нужен текст размером до 64 КиБ")
            except GLib.Error:
                self.toast("В буфере нет текста")
        self.get_clipboard().read_text_async(None, received)

    def cleanup_images(self):
        for folder in self.staged.values():
            folder.cleanup()
        self.staged.clear()

    def paste_image(self):
        version, peer = self.generation, self.recipient()
        if not peer:
            return
        def received(clipboard, result):
            try:
                texture = clipboard.read_texture_finish(result)
            except GLib.Error:
                texture = None
            if version == self.generation and peer == self.recipient():
                self.review_image(peer, texture)
        self.get_clipboard().read_texture_async(None, received)

    def review_image(self, peer, texture):
        if (texture is None or max(texture.get_width(), texture.get_height()) > 32768 or
                texture.get_width() * texture.get_height() > 32 << 20):
            self.toast("Нужно изображение до 32 мегапикселей")
            return
        version = self.generation
        dialog = Adw.AlertDialog(heading="Отправить изображение?", body=plain(peer["id"]), body_use_markup=False)
        dialog.set_extra_child(Gtk.Picture(paintable=texture, height_request=160, can_shrink=True))
        dialog.add_response("no", "Отмена")
        dialog.add_response("yes", "Отправить")
        dialog.set_default_response("no")
        dialog.set_close_response("no")
        def submit(_, response):
            if response != "yes" or version != self.generation or self.recipient() != peer:
                return
            if len(self.staged) >= 4:
                self.toast("Дождитесь обработки предыдущих изображений")
                return
            try:
                data = texture.save_to_png_bytes()
                if not data or data.get_size() > 64 << 20:
                    raise ValueError()
                folder = tempfile.TemporaryDirectory(prefix="TailShare-")
                path = Path(folder.name) / "Clipboard.png"
                try:
                    path.write_bytes(data.get_data())
                    if self.post("clipboard-image", value=str(path), **peer):
                        self.staged[str(path)] = folder
                finally:
                    if str(path) not in self.staged:
                        folder.cleanup()
            except (OSError, ValueError, GLib.Error):
                self.toast("Не удалось подготовить PNG размером до 64 МиБ")
        dialog.connect("response", submit)
        dialog.present(self)

    def open_link(self, value):
        scheme = link_scheme(value)
        if not scheme:
            self.toast("Не удалось проверить ссылку")
            return
        apps = [app for app in Gio.AppInfo.get_all_for_type("x-scheme-handler/" + scheme)
                if app.supports_uris() and app.get_id()]
        saved = preference(scheme)
        picker = Adw.ComboRow(title="Открыть в", use_subtitle=True)
        picker.set_model(Gtk.StringList.new(["Как в системе"] + [plain(a.get_display_name()) for a in apps]))
        picker.set_selected(next((i for i, app in enumerate(apps, 1) if app.get_id() == saved), 0))
        choices = Adw.PreferencesGroup()
        choices.add(picker)
        remember = Adw.SwitchRow(title=f"Запомнить для {scheme} в TailShare")
        choices.add(remember)
        # Plain text, with the entire URL accessible before opening.
        preview = Gtk.Label(label=value, selectable=True, wrap=True,
                            wrap_mode=Pango.WrapMode.WORD_CHAR, max_width_chars=42, xalign=0)
        box = Gtk.Box(orientation=V, spacing=12)
        box.append(Gtk.ScrolledWindow(child=preview, max_content_height=180, propagate_natural_height=True,
                                      hscrollbar_policy=Gtk.PolicyType.NEVER))
        box.append(choices)
        dialog = Adw.AlertDialog(heading="Открыть ссылку?")
        dialog.set_extra_child(box)
        dialog.add_response("no", "Отмена")
        dialog.add_response("yes", "Открыть")
        dialog.set_default_response("no")
        dialog.set_close_response("no")
        version = self.generation
        def launch(_, response):
            if response != "yes" or version != self.generation:
                return
            idx = picker.get_selected()
            if idx > len(apps):
                return
            try:
                ctx = self.get_display().get_app_launch_context()
                if idx:
                    apps[idx - 1].launch_uris([value], ctx)
                else:
                    Gio.AppInfo.launch_default_for_uri(value, ctx)
            except GLib.Error:
                self.toast("Нет подходящего приложения или запуск не удался")
                return
            if remember.get_active():
                try:
                    preference(scheme, apps[idx - 1].get_id() if idx else "")
                except (OSError, GLib.Error):
                    self.toast("Не удалось сохранить выбор")
        dialog.connect("response", launch)
        dialog.present(self)

    def changed(self, buf):
        self.send.set_sensitive(buf.get_char_count() > 0)
        self.attach.set_sensitive(buf.get_char_count() > 0)

    def draft(self):
        buf = self.text.get_buffer()
        value = buf.get_text(*buf.get_bounds(), False)
        if not value:
            return None
        if self.link.get_active():
            if not link_scheme(value):
                self.toast("Нужна ссылка HTTP(S), tg, discord, spotify, zoommtg или steam до 16 КиБ")
                return None
            return {"kind": "link", "value": value}
        if len(value.encode()) > 65536 or "\x00" in value:
            self.toast("Максимальный размер текста — 64 КиБ, без нулевых символов")
            return None
        return {"kind": "text", "value": value}

    def send_text(self):
        peer = self.recipient()
        part = self.draft() if peer else None
        if part and self.post("send" if part["kind"] == "link" else "text", value=part["value"], **peer):
            self.send.set_sensitive(False)

    def choose(self, method, callback):
        dialog = Gtk.FileDialog()
        version = self.generation
        def done(source, result):
            try:
                f = getattr(source, method + "_finish")(result)
                if version != self.generation:
                    return
                paths = [item.get_path() for item in f] if method == "open_multiple" else [f.get_path()]
                if len(paths) > 4096 or not all(paths) or len(json.dumps(paths, ensure_ascii=False).encode()) > 500 << 10:
                    self.toast("Выберите до 4096 локальных файлов с путями до 500 КиБ в сумме")
                    return
                callback(paths)
            except UnicodeError:
                self.toast("Выберите пути в кодировке UTF-8")
            except GLib.Error as err:
                if err.code != Gtk.DialogError.DISMISSED:
                    self.toast("Не удалось выбрать локальный файл")
        getattr(dialog, method)(self, None, done)

    def discard_selection(self):
        self.selection = None
        self.selection_group.set_visible(False)

    def stage_files(self, files):
        if self.selection:
            self.toast("Сначала отправьте или сбросьте предыдущий выбор")
            return False
        try:
            self.selection = local_paths(files)
        except ValueError:
            self.toast("Выберите до 4096 локальных файлов или папок без служебных символов")
            return False
        # A file-manager request never inherits the current destination.
        self.reselect = True
        self.set_peers([p for p in self.peers if p])
        paths = self.selection
        self.selection_row.set_subtitle(f"{len(paths)} шт. · {Path(paths[0]).name[:80]}")
        self.selection_group.set_visible(True)
        self.stack.set_visible_child_name("send")
        return True

    def review_selection(self):
        paths = self.selection
        peer = self.recipient()
        if not paths or not peer:
            self.toast("Выберите доверенное устройство в разделе «Получатель»")
            return
        try:
            snapshot = selection_info(paths)
        except (ValueError, OSError, RuntimeError):
            self.toast("Проверьте доступность файлов. Символические ссылки и специальные файлы запрещены.")
            return
        folders = sum(info[0] for info in snapshot)
        details = f"Получатель — {plain(peer['id'])}\nФайлов — {len(paths) - folders} · папок — {folders}"
        if folders:
            details += "\nПапки отправятся со всем содержимым."
        preview = "\n".join(("Папка · " if info[0] else file_hint(path)) + path
                            for path, info in zip(paths, snapshot))

        def enqueue():
            if self.selection is not paths or self.recipient() != peer:
                self.toast("Получатель или выбор изменился. Проверьте ещё раз.")
                return
            try:
                unchanged = snapshot == selection_info(paths)
            except (ValueError, OSError, RuntimeError):
                unchanged = False
            if not unchanged:
                self.toast("Файлы изменились. Проверьте выбор ещё раз.")
                return
            if len(paths) == 1:
                ok = self.post("folder" if folders else "file", value=paths[0], **peer)
            else:
                ok = self.post("selection" if folders else "files", paths=paths, **peer)
            if ok:
                self.discard_selection()

        self.confirm("Отправить выбор?", details, "Отправить", enqueue, preview=preview)

    def files(self, folder, with_message=False):
        peer = self.recipient()
        if not peer:
            return
        part = self.draft() if with_message else None
        if with_message and not part:
            return

        def review(paths):
            if not paths or self.recipient() != peer:
                return
            names = []
            for path in paths[:5]:
                name = Path(path).name
                names.append(("Папка · " if folder else file_hint(name)) + plain(name))
            if len(paths) > 5:
                names.append(f"И ещё {len(paths) - 5}")
            details = plain(peer["id"]) + "\n\n" + "\n".join(names)

            def enqueue():
                if self.recipient() != peer:
                    return
                if part:
                    self.post("bundle", paths=paths, parts=[part], **peer)
                elif folder or len(paths) == 1:
                    self.post("folder" if folder else "file", value=paths[0], **peer)
                else:
                    self.post("files", paths=paths, **peer)

            if part:
                if len(paths) >= 4096 or len(command_frame("bundle", paths=paths, parts=[part], **peer)) > 512 << 10:
                    self.toast("Сократите сообщение или выберите меньше файлов. Пакет вмещает до 4096 элементов.")
                    return
                generated = f"001-{part['kind']}.txt"
                if any(Path(p).name.casefold() == generated for p in paths):
                    self.toast(f"Имя {generated} занято. Переименуйте вложение.")
                    return
                details += f"\n{KINDS[part['kind']]} · {generated}"
                content = "ссылку" if part["kind"] == "link" else "текст"
                attachment = "всю папку" if folder else "файлы"
                title = f"Отправить {content} и {attachment}?"
                self.confirm(title, details, "Отправить вместе", enqueue, preview=part["value"])
            else:
                self.confirm("Отправить папку целиком?" if folder else "Отправить файлы?",
                             details, "Отправить", enqueue)

        self.choose("select_folder" if folder else "open_multiple", review)

    def scan(self):
        self.choose("open", lambda paths: self.post("decode-image", value=paths[0]))

    def save(self, ident):
        self.choose("save", lambda paths: self.post("save", id=ident, value=paths[0]))

    def stop_timer(self):
        if self.progress_timer is not None:
            GLib.source_remove(self.progress_timer)
            self.progress_timer = None

    def refresh_progress(self):
        # Don't retain windows or wake the app when no byte counter is active.
        active = False
        for item in (*self.progress.values(), *self.outgoing.values()):
            if item.transferring:
                item.render()
                active = True
        if not active:
            self.progress_timer = None
        return active

    def update_transfer(self, item, event):
        item.update(event)
        if item.transferring and self.progress_timer is None:
            self.progress_timer = GLib.timeout_add_seconds(3, self.refresh_progress)

    def redraw_inbox(self):
        self.progress.clear()
        while self.inbox.get_first_child():
            self.inbox.remove(self.inbox.get_first_child())
        self.inbox_page.set_badge_number(len(self.pending))
        self.empty.set_visible(not self.pending and not self.history)
        for e in [*self.pending.values(), *self.history]:
            ident = e["id"]
            group = Adw.PreferencesGroup()
            amount = GLib.format_size(e.get("total", 0))
            if e["type"] == "progress":
                item = TransferRow(lambda i=ident: self.post("cancel", id=i))
                self.progress[ident] = item
                self.update_transfer(item, e)
                group.add(item)
                self.inbox.append(group)
                continue
            hint = file_hint(e.get("name", "")) if e["kind"] == "file" else ""
            item = row(title_of(e), f"{hint}{e['peer']} · {amount}")
            if e["type"] == "offer":
                item.add_suffix(button(lambda i=ident: self.post("reject", id=i), icon="window-close-symbolic",
                                       tip="Отклонить", style="flat"))
                item.add_suffix(button(lambda i=ident: self.post("accept", id=i),
                                       label="Принять", style="suggested-action"))
            elif e["kind"] in ("text", "link"):
                if e["kind"] == "link" and link_scheme(e["value"]):
                    item.add_suffix(button(lambda v=e["value"]: self.open_link(v), label="Открыть…"))
                item.add_suffix(button(lambda v=e["value"]: self.copy(v), icon="edit-copy-symbolic",
                                       tip="Копировать", style="flat"))
                label = Gtk.Label(label=e["value"], selectable=True, wrap=True, wrap_mode=Pango.WrapMode.WORD_CHAR, xalign=0,
                                  margin_start=12, margin_end=12, margin_bottom=12, margin_top=12)
                group.add(item)
                group.add(label)
                self.inbox.append(group)
                continue
            else:
                item.add_suffix(button(lambda i=ident: self.save(i), label="В новую папку…" if e["kind"] == "batch" else "Сохранить копию…"))
            group.add(item)
            self.inbox.append(group)

    def event(self, e):
        kind = e["type"]
        if kind == "clipboard-imported":
            # Never remove a path provided by the helper. Only close our own temp dirs.
            folder = self.staged.pop(e.get("value"), None)
            if folder:
                folder.cleanup()
        elif kind == "interfaces":
            for item in self.addresses:
                self.lan.remove(item)
            self.addresses = []
            for ip in e["ips"]:
                item = row(ip, icon="network-wired-symbolic")
                item.add_suffix(button(lambda i=ip: self.switch(i), label="Включить LAN"))
                self.lan.add(item)
                self.addresses.append(item)
        elif kind == "ready":
            self.disconnected()
            self.session = e
            self.limits.set_sensitive(True)
            self.quota.set_value(e.get("quota", 8 << 30) >> 20)
            self.rate.set_value(e.get("rate", 0) >> 10)
            self.identity.set_sensitive(True)
            self.pair.set_sensitive(True)
            self.self_row.set_title(plain(e["self"]))
            self.self_row.set_subtitle(fp_display(e["fp"]))
            data = GLib.Bytes.new(base64.b64decode(e["qr"]))
            self.qr.set_paintable(Gdk.Texture.new_from_bytes(data))
            self.connection.set_subtitle(plain((e.get("ip") or "Tailscale") + " · " + e["self"]))
            self.stack.set_visible_child_name("send")
        elif kind == "peers":
            if self.session:
                self.set_peers(e["peers"])
                self.unpin.set_visible(any(p and p["id"] == self.peer_id.get_text() and p["trusted"] for p in self.peers))
        elif kind == "pair" and self.session:
            self.confirm_pin(e["id"], e["fp"])
        elif kind in ("error", "status"):
            if not self.session:
                self.connection.set_subtitle(plain(e["message"]))
                self.stack.set_visible_child_name("network")
            waiting = e["message"] == "Отправка…"
            self.transfer.set_visible(waiting or bool(self.outgoing))
            self.transfer.set_subtitle("Ожидание получателя" if waiting and not self.outgoing else "")
            if not waiting:
                self.changed(self.text.get_buffer())
                self.toast(e["message"])
        elif kind == "disconnected":
            self.disconnected()
            self.stack.set_visible_child_name("network")
        elif kind == "closed":
            self.cleanup_images()
            self.disconnected()
            self.stack.set_visible_child_name("network")
            self.toast("Локальная служба завершила работу")
        elif kind == "finished" and e.get("outgoing"):
            item = self.outgoing.pop(e.get("id"), None)
            if item:
                self.transfers.remove(item)
            self.transfer.set_visible(bool(self.outgoing))
            self.changed(self.text.get_buffer())
        elif self.session and kind in ("started", "progress") and e.get("outgoing"):
            ident = e["id"]
            if ident not in self.outgoing:
                item = TransferRow(lambda: self.post("cancel", id=ident, outgoing=True))
                self.outgoing[ident] = item
                self.transfers.add(item)
            self.update_transfer(self.outgoing[ident], dict(e, updated=time.monotonic()))
            self.transfer.set_subtitle("")
            self.transfer.set_visible(True)
        elif self.session and kind in ("offer", "received", "progress", "expired", "cancelled", "failed") and not e.get("outgoing"):
            if kind in ("offer", "progress"):
                e = dict(e, updated=time.monotonic())
                self.pending[e["id"]] = e
                if kind == "offer":
                    self.toast("Новый запрос на передачу")
                elif e["id"] in self.progress:
                    self.update_transfer(self.progress[e["id"]], e)
                    return
            else:
                self.pending.pop(e["id"], None)
                if kind == "failed":
                    self.toast("Не удалось завершить приём")
                if kind == "received":
                    self.history = [e] + self.history[:15]
            self.redraw_inbox()


class TailShare(Adw.Application):
    def __init__(self, backend):
        super().__init__(application_id=APP, flags=Gio.ApplicationFlags.HANDLES_OPEN)
        self.backend = backend

    def do_open(self, files, count, hint):
        self.do_activate()
        self.window.stage_files(files)

    def do_activate(self):
        if not self.get_active_window():
            self.window = Window(self, self.backend)
            refresh = Gio.SimpleAction.new("refresh", None)
            refresh.connect("activate", lambda *_: self.window.refresh())
            self.add_action(refresh)
            self.set_accels_for_action("app.refresh", ["<Control>r"])
        self.window.present()


if __name__ == "__main__":
    # %F and Nautilus supply paths. Never reinterpret URI arguments as local
    # paths, including file://host URIs for which GFile may drop the host.
    if any(re.match(r"^[A-Za-z][A-Za-z0-9+.-]*:", value) for value in sys.argv[1:]):
        sys.exit("Выберите локальные файлы вместо URI")
    sys.exit(TailShare(HERE / "tailshare").run(sys.argv))
