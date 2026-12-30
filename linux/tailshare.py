#!/usr/bin/python3
"""Native Linux shell for the TailShare companion. Only stdio connects the two."""
import base64
import ipaddress
import json
import os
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

from tailshare_i18n import LANGUAGE, OPTIONS, load_choice, save_choice, load_drive, save_drive, service_message, size_text, tr

# Set the language of in-process GTK controls before the toolkit starts.
# Applications launched for links keep the desktop's own language preference.
DESKTOP_LANGUAGE = os.environ.get("LANGUAGE")
if __name__ == "__main__":
    os.environ["LANGUAGE"] = LANGUAGE

import gi
gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Gtk, GObject, Pango

HERE = Path(__file__).resolve().parent
APP = "io.github.bropines.TailShare"
KINDS = {"batch": tr("File bundle"), "file": tr("File"), "image": tr("Image"), "link": tr("Link"), "text": tr("Text")}
PIN = re.compile("[0-9a-f]{64}")
V = Gtk.Orientation.VERTICAL
PRIVATE_LAN = tuple(map(ipaddress.IPv4Network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))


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
        (tr("Contacts"), "vcf vcard"),
        (tr("Calendar"), "ics ifb vcs"),
        (tr("Audio"), "aac aiff flac m4a mp3 oga ogg opus wav wma"),
        (tr("Video"), "3gp avi m4v mkv mov mp4 mpeg mpg webm wmv"),
        (tr("Location"), "geojson gpx kml kmz"),
        (tr("Note"), "md markdown org rst txt"),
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
    title = event.get("name") or KINDS.get(event.get("kind"), tr("Transfer"))
    if event.get("kind") == "batch" and event.get("count"):
        title = (tr("File bundle · 1 item") if event["count"] == 1
                 else tr("File bundle · {count} items", count=event["count"]))
    return plain(title)


def progress_text(event, stalled=False):
    if event.get("type") == "hashing":
        return tr("Preparing SHA-256 and waiting for approval")
    if event.get("type") == "started":
        return tr("Preparing or waiting for approval")
    if event.get("total", 0) <= 0:
        return tr("Waiting for approval") if event.get("outgoing") else tr("Receiving…")
    if event["done"] >= event["total"]:
        return tr("Waiting for delivery confirmation…") if event.get("outgoing") else tr("Verifying and saving…")
    text = tr("{done} of {total}", done=size_text(event["done"]), total=size_text(event["total"]))
    if stalled:
        return text + tr(" · Waiting for data…")
    if event.get("route"):
        text += " · " + event["route"]
    if event.get("speed", 0) > 0:
        text += " · " + size_text(event["speed"]) + tr("/s")
    if event.get("eta", 0) > 0:
        m, s = divmod(event["eta"], 60)
        h, m = divmod(m, 60)
        eta = f"{h}:{m:02d}:{s:02d}" if h else f"{m}:{s:02d}"
        text += tr(" · remaining ") + eta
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

    def __init__(self, cancel, discard=None):
        super().__init__(use_markup=False)
        box = Gtk.Box(spacing=12, margin_start=16, margin_end=12, margin_top=12, margin_bottom=12)
        self.set_child(box)
        details = Gtk.Box(orientation=V, spacing=5, hexpand=True)
        box.append(details)
        self.name = Gtk.Label(xalign=0, ellipsize=Pango.EllipsizeMode.MIDDLE)
        self.name.add_css_class("heading")
        details.append(self.name)
        self.bar = Gtk.ProgressBar()
        details.append(self.bar)
        self.detail = Gtk.Label(xalign=0, wrap=True, wrap_mode=Pango.WrapMode.WORD_CHAR)
        self.detail.add_css_class("caption")
        details.append(self.detail)
        self.spinner = Gtk.Spinner()
        box.append(self.spinner)
        self.pausing = discard is not None
        if discard:
            box.append(button(discard, icon="process-stop-symbolic", tip=tr("Cancel transfer"), style="flat"))
        self.cancel = button(cancel, icon="media-playback-pause-symbolic" if discard else "process-stop-symbolic",
                             tip=tr("Pause") if discard else tr("Cancel transfer"), style="flat")
        box.append(self.cancel)

    def update(self, event):
        self.event = event
        name = title_of(event)
        if self.get_title() != name:
            self.set_title(name)
            self.name.set_label(name)
            self.name.set_tooltip_text(name)
            self.cancel.set_tooltip_text((tr("Pause") + " · " if self.pausing else tr("Cancel transfer · ")) + name)
            self.bar.update_property([Gtk.AccessibleProperty.LABEL], [name])
        total, done = event.get("total", 0), event.get("done", 0)
        self.transferring = event.get("type") != "hashing" and total > 0 and done < total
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
        if waiting:
            self.detail.add_css_class("warning")
        else:
            self.detail.remove_css_class("warning")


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

    MAX_FRAME = 4 << 20

    def read(self):
        try:
            while not self.closed:
                line = self.proc.stdout.readline(self.MAX_FRAME + 2)
                if not line.endswith(b"\n") or len(line) > self.MAX_FRAME + 1:
                    break
                event = json.loads(line)
                if not isinstance(event, dict):
                    break
                GLib.idle_add(self.dispatch, event)
        except (OSError, ValueError, RecursionError):
            pass
        finally:
            self.proc.stdout.close()
            if not self.closed:
                GLib.idle_add(self.dispatch, {"type": "closed"})

    def dispatch(self, event):
        if not self.closed:
            self.deliver(event)
        return GLib.SOURCE_REMOVE

    def close(self, *, background=False):
        if self.closed:
            return
        self.closed = True
        try:
            self.pipe.put_nowait(None)
        except queue.Full:
            pass
        if background:
            threading.Thread(target=self.reap, daemon=False).start()
        else:
            self.reap()

    def reap(self):
        try:
            self.proc.wait(timeout=1)
        except subprocess.TimeoutExpired:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=1)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()


class Drive:
    """The local opt-in only shows the page. A share requires fresh consent."""
    PAGE_SIZE = 30

    def __init__(self, window):
        self.window = window
        self.toggle = Adw.SwitchRow(title=tr("Show Drive"), active=load_drive(),
                                    subtitle=tr("Browse paired devices. Sharing a folder requires confirmation."))
        self.ram = Adw.SpinRow.new_with_range(0, 512, 1)
        self.ram.set_title(tr("Drive memory cache, MiB"))
        self.disk = Adw.SpinRow.new_with_range(0, 65536, 1)
        self.disk.set_title(tr("Drive disk cache, MiB"))
        self.disk.set_subtitle(tr("0 disables caching. Pinning requires a disk cache."))
        self.prefetch = Adw.SwitchRow(title=tr("Prefetch Drive blocks"))
        self.controls = (self.ram, self.disk, self.prefetch)
        for spin in (self.ram, self.disk):
            spin.connect("notify::value", window.update_limits)
        self.prefetch.connect("notify::active", window.update_limits)
        self.toggle.connect("notify::active", self.changed)
        self.page, page = window.page("drive", "Drive", "drive-harddisk-symbolic")
        page.set_spacing(12)
        top = Adw.PreferencesGroup()
        page.append(top)
        self.sharing = row(tr("Read-only for one hour"), icon="folder-publicshare-symbolic")
        self.sharing.add_suffix(button(lambda: self.request("stop"), label=tr("Stop sharing")))
        top.add(self.sharing)
        self.mounted = row("WebDAV", icon="folder-remote-symbolic")
        self.mounted.add_suffix(button(lambda: self.request("unmount"), label=tr("Disconnect")))
        top.add(self.mounted)
        self.reveal = Gtk.ToggleButton(label=tr("Show secret address"))
        self.address = Gtk.Label(selectable=True, wrap=True, wrap_mode=Pango.WrapMode.CHAR)
        self.reveal.connect("toggled", self.toggle_address)
        window.stack.connect("notify::visible-child", lambda *_: self.reveal.set_active(False))
        page.append(self.reveal)
        page.append(self.address)
        self.device = Adw.ComboRow(title=tr("Trusted device"), use_subtitle=True, use_markup=False)
        self.device.connect("notify::selected", self.selected)
        top.add(self.device)
        self.remote = Gtk.Box(spacing=8, homogeneous=True)
        self.browse = button(lambda: self.request("list", **self.peer()), label=tr("Browse files"),
                             style="suggested-action")
        self.share = button(self.choose_share, label=tr("Share folder…"))
        self.remote.append(self.browse)
        self.remote.append(self.share)
        page.append(self.remote)
        self.mount = button(self.ask_mount, label=tr("Connect WebDAV…"))
        page.append(self.mount)
        self.local = Gtk.Box(spacing=8, homogeneous=True)
        self.pins = button(lambda: self.request("pins"), label=tr("Pinned files"))
        self.local.append(self.pins)
        self.local.append(button(self.clear, label=tr("Clear cache…")))
        page.append(self.local)
        progress = Gtk.Box(spacing=8)
        self.spinner = Gtk.Spinner()
        progress.append(self.spinner)
        self.status = Gtk.Label(wrap=True, wrap_mode=Pango.WrapMode.WORD_CHAR, xalign=0, hexpand=True)
        progress.append(self.status)
        self.cancel = button(self.cancel_request, label=tr("Cancel"))
        progress.append(self.cancel)
        page.append(progress)
        self.results = Gtk.Box(orientation=V, spacing=8)
        page.append(self.results)
        self.search = Gtk.SearchEntry(placeholder_text=tr("Search by name or path"))
        self.search.connect("search-changed", lambda *_: self.render(0))
        self.results.append(self.search)
        self.listbox = Gtk.ListBox(selection_mode=Gtk.SelectionMode.NONE)
        self.listbox.add_css_class("boxed-list")
        self.results.append(self.listbox)
        pager = Gtk.Box(spacing=8)
        self.previous = button(lambda: self.render(self.offset - self.PAGE_SIZE),
                               icon="go-previous-symbolic", tip=tr("Previous page"))
        self.count = Gtk.Label(hexpand=True)
        self.next = button(lambda: self.render(self.offset + self.PAGE_SIZE),
                           icon="go-next-symbolic", tip=tr("Next page"))
        for widget in (self.previous, self.count, self.next):
            pager.append(widget)
        self.results.append(pager)
        self.peers = []
        self.show_controls()
        self.reset()

    def settings(self):
        return dict(ram=int(self.ram.get_value()), disk=int(self.disk.get_value()),
                    prefetch=self.prefetch.get_active())

    def restore(self):
        session = self.window.session or {}
        self.ram.set_value(session.get("ram", 0))
        self.disk.set_value(session.get("disk", 0))
        self.prefetch.set_active(session.get("prefetch", False))
        self.update()

    def show_controls(self):
        enabled = self.toggle.get_active()
        self.page.set_visible(enabled)
        for control in self.controls:
            control.set_visible(enabled)

    def changed(self, *_):
        self.show_controls()
        if not self.toggle.get_active():
            self.reset()
            self.restore()
        try:
            save_drive(self.toggle.get_active())
        except OSError:
            self.window.toast(tr("Could not save the Drive preference"))

    def reset(self):
        self.pending = None
        self.hide_mount()
        self.share_peer = None
        self.sharing.set_visible(False)
        self.sharing.set_subtitle("")
        self.status.set_text("")
        self.clear_list()
        self.update()

    def clear_list(self):
        self.source = None
        self.items = []
        self.search.set_text("")
        self.results.set_visible(False)
        self.render(0)

    def update(self):
        busy = bool(self.pending)
        sharing = self.sharing.get_visible()
        mounted = self.mounted.get_visible()
        self.toggle.set_sensitive(not busy and not sharing and not mounted)
        self.mount.set_visible(not mounted)
        self.mount.set_sensitive(bool(self.peer()) and not busy)
        self.device.set_sensitive(bool(self.peers) and not busy)
        self.remote.set_sensitive(bool(self.peer()) and not busy)
        self.share.set_sensitive(not sharing)
        self.local.set_sensitive(bool(self.window.session) and not busy)
        self.results.set_sensitive(not busy)
        self.spinner.set_visible(busy)
        self.spinner.set_spinning(busy)
        self.cancel.set_visible(busy and self.pending[0] not in ("clear", "remove"))

    def cancel_request(self):
        if self.pending:
            self.request({"share": "stop", "mount": "unmount"}.get(self.pending[0], "cancel"))

    def peer(self):
        i = self.device.get_selected()
        return self.peers[i] if i < len(self.peers) else {}

    def set_peers(self, peers):
        old = self.peer()
        trusted = [p for p in peers if p.get("trusted") and PIN.fullmatch(p.get("fp", ""))]
        entries = [dict(id=p["id"], fp=p["fp"]) for p in trusted]
        # ComboRow may briefly select the first element while replacing its model.
        self.replacing = True
        labels = [plain(p.get("name") or p["id"]) + " · " + plain(p["id"]) for p in trusted]
        self.device.set_model(Gtk.StringList.new(labels or [tr("No paired devices")]))
        self.device.set_selected(entries.index(old) if old in entries else 0)
        self.peers = entries
        if self.mount_peer and self.mount_peer not in entries:
            self.hide_mount()
            self.request("unmount")
        if self.share_peer and self.share_peer not in entries:
            self.share_peer = None
            self.sharing.set_subtitle("")
            self.request("stop")
        if self.pending and self.pending[0] in ("mount", "share"):
            fields = self.pending[1]
            if dict(id=fields.get("id"), fp=fields.get("fp")) not in entries:
                fields["stale"] = True
        self.replacing = False
        self.selected()

    def selected(self, *_):
        if getattr(self, "replacing", False):
            return
        self.update()
        if self.source and self.source != self.peer():
            self.clear_list()
            self.status.set_text("")

    def request(self, action, **fields):
        if not self.toggle.get_active() or not self.window.session:
            return
        if self.pending and action not in ("stop", "cancel", "unmount"):
            return
        if action in ("list", "share", "pin", "mount") or "id" in fields:
            if not self.peer() or any(fields.get(k) != v for k, v in self.peer().items()):
                self.window.toast(tr("Device changed. Refresh the list."))
                return
        if not self.window.post("drive-" + action, **fields):
            return
        if action in ("list", "pins"):
            self.clear_list()
        if action not in ("stop", "cancel", "unmount"):
            self.pending = (action, fields)
            self.status.remove_css_class("error")
            self.status.set_text(tr("Saving…") if action in ("get", "pin") else tr("Working…"))
            self.update()

    def ask_mount(self):
        peer = self.peer()
        if peer:
            self.window.confirm(tr("Connect WebDAV for one hour?"),
                                tr("Read files from {peer} in Files. Read files may remain on this computer. Anyone with the secret address on this computer can access the folder. Keep the address private.",
                                   peer=plain(peer["id"])), tr("Connect"),
                                lambda: self.request("mount", **peer), preview=fp_display(peer["fp"]))

    def toggle_address(self, *_):
        show = bool(self.url and self.reveal.get_active())
        self.address.set_text(self.url if show else "")
        self.address.set_visible(show)
        self.reveal.set_label(tr("Hide secret address") if show else tr("Show secret address"))

    def hide_mount(self):
        self.url = ""
        self.mount_peer = None
        self.reveal.set_active(False)
        self.toggle_address()
        self.reveal.set_visible(False)
        self.mounted.set_visible(False)
        self.mounted.set_subtitle("")

    def choose_share(self):
        peer = self.peer()

        def review(paths):
            folder = Path(paths[0])
            if not folder.is_absolute() or folder.parent == folder or not str(folder).isprintable():
                self.window.toast(tr("Choose a local folder below the filesystem root"))
                return
            self.window.confirm(tr("Allow reading for one hour?"),
                                tr("{peer} can read and copy all files, including hidden files, in this folder and every subfolder. Stop sharing earlier in Drive.",
                                   peer=plain(peer["id"])),
                                tr("Share"), lambda: self.request("share", **peer, value=str(folder)),
                                preview=str(folder) + "\n\n" + fp_display(peer["fp"]))

        if peer:
            self.window.choose("select_folder", review)

    def clear(self):
        self.window.confirm(tr("Clear Drive cache?"), tr("This also deletes pinned copies on this computer."),
                            tr("Clear"), lambda: self.request("clear"))

    def save(self, request):
        def output(paths):
            if Path(paths[0]).is_absolute() and not os.path.lexists(paths[0]):
                self.request("get", paths=paths, **request)
            else:
                self.window.toast(tr("Choose a new local file"))

        self.window.choose("save", output)

    def remove_pin(self, item):
        self.window.confirm(tr("Remove this offline copy?"),
                            tr("The original on the other device will stay intact."),
                            tr("Remove copy"), lambda: self.request("remove", value=item["id"]),
                            preview=plain(item["name"]) + "\n" + plain(item["id"]))

    def show_thumbnail(self, encoded):
        try:
            if len(encoded) > 768 * 1024:
                raise ValueError()
            data = base64.b64decode(encoded, validate=True)
            if (not data.startswith(b"\x89PNG\r\n\x1a\n\0\0\0\rIHDR")
                    or not 1 <= int.from_bytes(data[16:20], "big") <= 320
                    or not 1 <= int.from_bytes(data[20:24], "big") <= 320):
                raise ValueError()
            texture = Gdk.Texture.new_from_bytes(GLib.Bytes.new(data))
        except (ValueError, GLib.Error):
            self.status.set_text(tr("Invalid image preview"))
            return
        dialog = Adw.AlertDialog(heading=tr("Image preview"))
        dialog.set_extra_child(Gtk.Picture.new_for_paintable(texture))
        dialog.add_response("close", tr("Close"))
        dialog.present(self.window)

    def render(self, offset):
        while self.listbox.get_first_child():
            self.listbox.remove(self.listbox.get_first_child())
        query = self.search.get_text().strip().casefold()
        matches = [item for item in self.items if query in item["name"].casefold()]
        self.offset = max(0, offset) if offset < len(matches) else 0
        end = min(len(matches), self.offset + self.PAGE_SIZE)
        self.previous.set_sensitive(self.offset > 0)
        self.next.set_sensitive(end < len(matches))
        self.count.set_text(f"{self.offset+1}–{end} / {len(matches)}" if end else tr("No files"))
        for item in matches[self.offset:end]:
            if item.get("dir"):
                self.listbox.append(row(item["name"], tr("Folder"), "folder-symbolic"))
                continue
            entry = row(item["name"], size_text(item.get("size", 0)))
            entry.set_title_lines(2)
            entry.set_tooltip_text(plain(item["name"]))
            fields = dict(self.source, value=item["id"])
            entry.add_suffix(button(lambda q=fields: self.request("preview", **q),
                                    icon="view-reveal-symbolic", tip=tr("Text preview"), style="flat"))
            if item.get("size", 0) <= 16 << 20:
                entry.add_suffix(button(lambda q=fields: self.request("thumbnail", **q),
                                        icon="image-x-generic-symbolic",
                                        tip=tr("Image preview · PNG or JPEG up to 16 MiB and 16 MP"), style="flat"))
            if self.source:
                pin = button(lambda q=fields, name=item["name"]: self.request("pin", paths=[name], **q), icon="starred-symbolic",
                             tip=tr("Pin offline"), style="flat")
                if not self.window.session.get("disk"):
                    pin.set_sensitive(False)
                    pin.set_tooltip_text(tr("Enable disk caching in Network"))
                entry.add_suffix(pin)
            else:
                entry.add_suffix(button(lambda i=item: self.remove_pin(i), icon="user-trash-symbolic",
                                        tip=tr("Remove copy"), style="flat"))
            entry.add_suffix(button(lambda q=fields: self.save(q), icon="document-save-as-symbolic",
                                    tip=tr("Save a copy…")))
            self.listbox.append(entry)

    def event(self, event):
        action = event.get("action")
        if not isinstance(action, str) or not isinstance(event.get("value", ""), str):
            return
        value = event.get("value", "")
        if action == "unmount":
            if self.pending and self.pending[0] == "mount":
                self.pending = None
                self.status.set_text("")
            self.hide_mount()
            if not self.pending:
                self.status.set_text("")
            self.update()
            self.window.toast(tr("WebDAV disconnected"))
            return
        if action == "stop":
            if self.pending and self.pending[0] == "share":
                self.pending = None
                self.status.set_text("")
            self.share_peer = None
            self.sharing.set_visible(False)
            self.sharing.set_subtitle("")
            self.update()
            self.window.toast(tr("Sharing stopped"))
            return
        if action == "error":
            self.pending = None
            self.status.add_css_class("error")
            self.status.set_text(tr("Drive operation failed · {reason}", reason=plain(value)))
            self.update()
            return
        if not self.pending or action not in ("cancel", self.pending[0]):
            return
        _, fields = self.pending
        self.pending = None
        self.status.set_text("")
        if action == "mount":
            match = re.fullmatch(r"http://127\.0\.0\.1:([1-9][0-9]{0,4})/[A-Za-z0-9_-]+/", value)
            if (not match or int(match[1]) > 65535 or fields != self.peer()
                    or event.get("peer") != fields["id"]):
                self.request("unmount")
                self.status.set_text(tr("Cannot verify WebDAV connection"))
            else:
                self.mount_peer = fields
                self.url = "dav://" + value.removeprefix("http://")
                self.mounted.set_subtitle(plain(fields["id"]) + " · " + tr("Read-only for one hour"))
                self.mounted.set_visible(True)
                self.reveal.set_visible(True)
                self.status.set_text(tr("In Files, press Ctrl+L and enter the secret address."))
        elif action == "share":
            peer = dict(id=fields["id"], fp=fields["fp"])
            if fields.get("stale") or peer not in self.peers or event.get("peer") != fields["id"]:
                self.request("stop")
                self.update()
                return
            self.share_peer = peer
            self.sharing.set_subtitle(plain(fields["id"] + " · " + fields["value"]))
            self.sharing.set_visible(True)
        elif action == "cancel":
            self.status.set_text(tr("Operation cancelled"))
        elif "id" in fields and (event.get("peer") not in (None, "", fields["id"]) or
                                 any(self.peer().get(k) != fields[k] for k in ("id", "fp"))):
            self.status.set_text(tr("Device changed. Refresh the list."))
        elif action in ("list", "pins"):
            self.source = fields
            self.items = event.get("items") or []
            self.status.set_text(tr("Pinned files") if action == "pins" else tr("Files"))
            self.render(0)
            self.results.set_visible(True)
        elif action == "thumbnail":
            self.show_thumbnail(value)
        elif action == "remove":
            self.clear_list()
            self.status.set_text(tr("Offline copy removed"))
        elif action == "preview":
            dialog = Adw.AlertDialog(heading=tr("Text preview"))
            text = Gtk.Label(label=value.replace("\0", "�"), selectable=True, wrap=True,
                             wrap_mode=Pango.WrapMode.WORD_CHAR, max_width_chars=48, xalign=0)
            dialog.set_extra_child(Gtk.ScrolledWindow(child=text, max_content_height=300,
                                                       propagate_natural_height=True,
                                                       hscrollbar_policy=Gtk.PolicyType.NEVER))
            dialog.add_response("close", tr("Close"))
            dialog.present(self.window)
        elif action == "get":
            self.status.set_text(tr("Saved · {path}", path=plain(fields["paths"][0])))
        elif action == "pin":
            self.status.set_text(tr("Available offline"))
        elif action == "clear":
            if self.source == {}:
                self.clear_list()
            self.status.set_text(tr("Cache cleared"))
        self.update()


def qr_picture(description):
    return Gtk.Picture(height_request=218, width_request=218, halign=Gtk.Align.CENTER,
                       alternative_text=description)


def show_qr(picture, encoded):
    try:
        data = GLib.Bytes.new(base64.b64decode(encoded, validate=True))
        texture = Gdk.Texture.new_from_bytes(data)
    except (ValueError, GLib.Error):
        texture = None
    picture.set_paintable(texture)
    picture.set_visible(texture is not None)


class Tools:
    """A session-scoped modal. The helper owns the catalog and validates each request."""
    OUTPUT_LIMIT = 65536

    def __init__(self, window):
        self.window = window
        self.dialog = Adw.Dialog(title=tr("Tools"), content_width=590, content_height=640)
        body = Gtk.Box(orientation=V, spacing=14, margin_top=12, margin_bottom=16,
                       margin_start=16, margin_end=16)
        toolbar = Adw.ToolbarView(content=Gtk.ScrolledWindow(child=body, hscrollbar_policy=Gtk.PolicyType.NEVER))
        toolbar.add_top_bar(Adw.HeaderBar())
        # Keep consent controls reachable even when the form is scrolled to its output.
        self.requests = Gtk.ScrolledWindow(max_content_height=160, propagate_natural_height=True,
                                           hscrollbar_policy=Gtk.PolicyType.NEVER)
        toolbar.add_top_bar(self.requests)
        self.update_requests()
        self.dialog.set_child(toolbar)
        self.dialog.connect("closed", self.closed)
        self.running = None
        self.catalog = sorted(window.session["tools"], key=lambda t: self.localized(t, "group", "groupRu"))
        self.form = Gtk.Box(orientation=V, spacing=12)
        body.append(self.form)
        choices = Adw.PreferencesGroup()
        self.form.append(choices)
        self.selector = Adw.ComboRow(title=tr("Tool"), use_markup=False, use_subtitle=True, enable_search=True,
                                     model=Gtk.StringList.new([self.title(t) for t in self.catalog]))
        choices.add(self.selector)
        self.help = Gtk.Label(wrap=True, xalign=0)
        self.form.append(self.help)
        self.warning = Gtk.Label(wrap=True, xalign=0, label=tr(
            "Receiving will pause. Finish transfers, resolve requests and stop Drive activity first."))
        self.warning.add_css_class("warning")
        self.form.append(self.warning)
        self.fields = None
        controls = Gtk.Box(spacing=8)
        body.append(controls)
        self.spinner = Gtk.Spinner()
        controls.append(self.spinner)
        self.status = Gtk.Label(xalign=0, wrap=True, hexpand=True)
        controls.append(self.status)
        self.run = button(self.submit, label=tr("Run"), style="suggested-action")
        self.stop = button(self.cancel, label=tr("Stop"), style="destructive-action")
        self.stop.set_visible(False)
        controls.append(self.run)
        controls.append(self.stop)
        self.guest_qr = qr_picture(tr("One-time guest download QR code"))
        body.append(self.guest_qr)
        self.output = Gtk.TextView(editable=False, monospace=True, wrap_mode=Gtk.WrapMode.WORD_CHAR,
                                   left_margin=10, right_margin=10, top_margin=8, bottom_margin=8)
        self.output.get_buffer().set_enable_undo(False)
        scroll = Gtk.ScrolledWindow(child=self.output, min_content_height=150, vexpand=True,
                                    hscrollbar_policy=Gtk.PolicyType.NEVER)
        scroll.add_css_class("card")
        body.append(scroll)
        self.selector.connect("notify::selected", self.render)
        self.render()

    @staticmethod
    def localized(item, key, ru):
        return (item.get(ru) if LANGUAGE == "ru" else None) or item.get(key, "")

    def title(self, tool):
        return self.localized(tool, "group", "groupRu") + " · " + self.localized(tool, "title", "ru")

    def update_requests(self):
        offers = [e for e in self.window.pending.values() if e["type"] == "offer"]
        self.requests.set_visible(bool(offers))
        if not offers:
            self.requests.set_child(None)
            return
        group = Adw.PreferencesGroup(title=tr("Inbox"), margin_start=16, margin_end=16, margin_bottom=8)
        for event in offers:
            group.add(self.window.inbox_row(event))
        self.requests.set_child(group)

    def clear_output(self):
        self.guest_qr.set_visible(False)
        self.guest_qr.set_paintable(None)
        self.output.get_buffer().set_text("")

    def render(self, *_):
        self.tool = self.catalog[self.selector.get_selected()]
        self.help.set_label(self.localized(self.tool, "help", "helpRu"))
        self.warning.set_visible(bool(self.tool.get("exclusive")))
        self.run.set_label(tr("Review…") if self.tool.get("confirm") else tr("Run"))
        self.status.set_label("")
        self.clear_output()
        if self.fields:
            self.form.remove(self.fields)
        self.fields = Adw.PreferencesGroup()
        self.form.append(self.fields)
        self.inputs = []
        self.peer = None
        self.devices = []
        for field in self.tool.get("fields") or []:
            kind = field["type"]
            label = self.localized(field, "label", "ru")
            if field.get("optional") and kind != "bool":
                label += tr(" (optional)")
            default = field.get("default", "")
            if kind == "peer":
                widget = self.peer = Adw.ComboRow(title=label, use_markup=False, use_subtitle=True)
                self.set_peers(self.window.peers)
            elif kind == "bool":
                widget = Adw.SwitchRow(title=label, use_markup=False, active=default == "true")
            else:
                widget = Adw.EntryRow(title=label, use_markup=False, text=default)
                if kind in ("file", "folder"):
                    method = "open" if kind == "file" else "select_folder"
                    widget.add_suffix(button(lambda m=method, w=widget: self.window.choose(
                        m, lambda paths: w.set_text(paths[0])), icon="folder-open-symbolic",
                        tip=tr("Choose…"), style="flat"))
                elif kind == "number":
                    widget.set_input_purpose(Gtk.InputPurpose.NUMBER)
                elif kind == "ip":
                    widget.set_tooltip_text(tr("Private IPv4 address"))
            self.fields.add(widget)
            self.inputs.append((field, widget))

    def selected_peer(self):
        index = self.peer.get_selected()
        return self.devices[index - 1] if 0 < index <= len(self.devices) else ("", "")

    def set_peers(self, peers):
        if self.peer is None:
            return
        old = self.selected_peer()
        trusted = [p for p in peers if p.get("trusted") and PIN.fullmatch(p.get("fp", ""))]
        self.devices = [(p["id"], p["fp"]) for p in trusted]
        labels = [tr("Choose a recipient") if trusted else tr("No paired devices")]
        labels += [plain(p.get("name") or p["id"]) + " · " + plain(p["id"]) +
                   ("" if p.get("online") else tr(" · Offline")) for p in trusted]
        self.peer.set_model(Gtk.StringList.new(labels))
        self.peer.set_selected(self.devices.index(old) + 1 if old in self.devices else 0)

    def request(self):
        w = self.window
        if self.tool.get("exclusive") and (w.pending or w.outgoing or w.transfer.get_visible()
                or w.drive.pending or w.drive.sharing.get_visible() or w.drive.mounted.get_visible()):
            self.status.set_label(self.warning.get_label())
            return None
        options, fp = {}, ""
        for field, widget in self.inputs:
            kind = field["type"]
            if kind == "peer":
                value, fp = self.selected_peer()
            elif kind == "bool":
                value = "true" if widget.get_active() else "false"
            else:
                value = widget.get_text()
            valid = not value and field.get("optional")
            if value:
                valid = bool(value.strip()) and len(value.encode()) <= 4096 and not re.search(r"[\r\n\x00]", value)
            if valid and value and kind == "number":
                maximum = {"limit": 1 << 20, "index": 10, "count": 100}.get(field["key"], (1 << 40) - 1)
                valid = re.fullmatch(r"[0-9]+", value) and 0 < int(value) <= maximum
            if valid and value and kind in ("file", "folder"):
                valid = os.path.isabs(value)
            if valid and value and kind == "ip":
                try:
                    valid = any(ipaddress.IPv4Address(value) in subnet for subnet in PRIVATE_LAN)
                except ValueError:
                    valid = False
            if valid and value and self.tool["id"].startswith("relay-") and field["key"] == "url":
                try:
                    origin = urlsplit(value)
                    valid = (origin.scheme == "https" and origin.hostname and origin.port != 0
                             and origin.path in ("", "/") and not re.search(r"[?#@\\\s]", value))
                except ValueError:
                    valid = False
            if valid and value and self.tool["id"] == "relay-receive":
                if field["key"] == "id":
                    valid = re.fullmatch(r"[a-f0-9]{32}", value)
                elif field["key"] == "sha256":
                    valid = re.fullmatch(r"[a-fA-F0-9]{64}", value)
                elif field["key"] == "name":
                    valid = (value == value.strip() and not value.endswith(".")
                             and not re.search(r'[/\\:<>"|?*]', value))
            if not valid:
                self.status.set_label(tr("Check {field}", field=widget.get_title()))
                widget.grab_focus()
                return None
            options[field["key"]] = value
        return dict(value=self.tool["id"], options=options, fp=fp, accepted=True, lang=LANGUAGE)

    def submit(self):
        if self.running:
            return
        request = self.request()
        if request is None:
            return

        def start():
            if self.window.tools is not self or self.running or request != self.request():
                return
            if self.window.post("tool", **request):
                self.clear_output()
                self.status.set_label(tr("Starting…"))
                self.busy(True)
            else:
                self.status.set_label(tr("Could not queue the command. Check the data size and connection."))

        if self.tool.get("confirm"):
            lines = [widget.get_title() + " — " + plain(request["options"][field["key"]])
                     for field, widget in self.inputs if request["options"][field["key"]]]
            if request["fp"]:
                lines.append(fp_display(request["fp"]))
            self.window.confirm(self.title(self.tool), self.help.get_label(), tr("Run"), start,
                                preview="\n".join(lines))
        else:
            start()

    def busy(self, active):
        self.running = self.tool["id"] if active else None
        self.dialog.set_can_close(not active)
        self.form.set_sensitive(not active)
        self.run.set_visible(not active)
        self.stop.set_visible(active)
        self.stop.set_sensitive(active)
        self.spinner.set_spinning(active)

    def cancel(self):
        if self.running and self.window.post("tool-cancel"):
            self.stop.set_sensitive(False)
            if self.running == "guest":
                self.clear_output()
            self.status.set_label(tr("Stopping…"))

    def event(self, event):
        if not self.running or event.get("id") != self.running:
            return
        action = event.get("action")
        if not isinstance(action, str) or not isinstance(event.get("value", ""), str):
            return
        if self.running == "guest":
            if action in ("done", "error"):
                self.clear_output()
            elif action == "output":
                if not self.stop.get_sensitive():
                    return
                if event.get("qr"):
                    show_qr(self.guest_qr, event["qr"])
        if action == "started" and self.stop.get_sensitive():
            self.status.set_label(tr("Running…"))
        # A terminal error can echo the entire guest URL. Never render it.
        value = event.get("value")
        if value and (self.running != "guest" or action == "output"):
            buf = self.output.get_buffer()
            buf.insert(buf.get_end_iter(), value[-self.OUTPUT_LIMIT:])
            excess = buf.get_char_count() - self.OUTPUT_LIMIT
            if excess > 0:
                buf.delete(buf.get_start_iter(), buf.get_iter_at_offset(excess))
            self.output.scroll_to_iter(buf.get_end_iter(), 0, False, 0, 0)
        if action in ("error", "done"):
            self.busy(False)
            self.status.set_label(tr("Failed") if action == "error" else tr("Finished"))

    def closed(self, *_):
        self.clear_output()
        if self.window.tools is self:
            self.window.tools = None


MCP_GRANTS = {
    "send": tr("List paired device names and IDs. Request sending text, links or a file you choose."),
    "receive": tr("Read pending offer details. Request accepting or declining an offer."),
    "manage": tr("Read transfer details. Request pausing, resuming or cancelling a transfer."),
}
MCP_ACTIONS = {
    "text": ("send", tr("Send text via MCP?"), tr("Send")),
    "link": ("send", tr("Send a link via MCP?"), tr("Send")),
    "file": ("send", tr("Choose a file to send via MCP?"), tr("Choose file…")),
    "accept": ("receive", tr("Accept an offer via MCP?"), tr("Accept")),
    "reject": ("receive", tr("Decline an offer via MCP?"), tr("Decline")),
    "pause": ("manage", tr("Pause a transfer via MCP?"), tr("Pause")),
    "resume": ("manage", tr("Resume a transfer via MCP?"), tr("Resume")),
    "cancel": ("manage", tr("Cancel a transfer via MCP?"), tr("Cancel transfer")),
}


def mcp_display(value):
    # Keep control characters visible. Neither markup nor auto-linking is enabled.
    return "".join(f"\\u{{{ord(c):04x}}}" if not c.isprintable() and c != "\n" else c for c in value)


class MCPApproval:
    """One local approval, including the optional file picker, until revocation."""

    def __init__(self, window, event):
        self.window = window
        self.id = event["id"]
        self.picker = None
        self.action = event["action"]
        _, title, yes = MCP_ACTIONS[self.action]
        details = mcp_display(event["peer"]) + "\n" + fp_display(event["fp"])
        self.dialog = Adw.AlertDialog(heading=title, body=details, body_use_markup=False)
        if self.action != "file":
            label = Gtk.Label(label=mcp_display(event["value"]), selectable=True, wrap=True,
                              wrap_mode=Pango.WrapMode.WORD_CHAR, max_width_chars=42, xalign=0)
            self.dialog.set_extra_child(Gtk.ScrolledWindow(child=label, max_content_height=220,
                                                            propagate_natural_height=True,
                                                            hscrollbar_policy=Gtk.PolicyType.NEVER))
        self.dialog.add_response("no", tr("Deny request"))
        self.dialog.add_response("yes", yes)
        self.dialog.set_default_response("no")
        self.dialog.set_close_response("no")
        self.dialog.connect("response", self.respond)

    def expire(self):
        self.window.mcp_pending = None
        if self.picker:
            self.picker.cancel()
        else:
            self.dialog.force_close()

    def decide(self, accepted, **fields):
        if self.window.mcp_pending is self:
            self.window.mcp_pending = None
            self.window.post("mcp-decision", id=self.id, accepted=accepted, **fields)

    def respond(self, _, response):
        if self.window.mcp_pending is not self or self.picker:
            return
        if response == "yes" and self.action == "file":
            self.picker = Gio.Cancellable()
            dialog = Gtk.FileDialog(title=tr("Choose a file to send via MCP?"), accept_label=tr("Send"))
            dialog.open(self.window, self.picker, self.selected)
        else:
            self.decide(response == "yes")

    def selected(self, dialog, result):
        if self.window.mcp_pending is not self:
            return
        try:
            path, = local_paths([dialog.open_finish(result)])
            if selection_info([path])[0][0]:
                raise ValueError()
        except GLib.Error:
            self.decide(False)
        except (OSError, ValueError, RuntimeError):
            self.window.toast(tr("Could not select the local file"))
            self.decide(False)
        else:
            self.decide(True, value=path)


class Window(Adw.ApplicationWindow):
    def __init__(self, app, backend):
        super().__init__(application=app, title="TailShare", default_width=820, default_height=710)
        Gtk.IconTheme.get_for_display(self.get_display()).add_search_path(str(HERE))
        self.set_icon_name(APP)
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
        self.encoding_image = False
        self.addresses = []
        self.lan_actions = []
        self.stack = Adw.ViewStack()
        self.overlay = Adw.ToastOverlay()
        self.set_content(self.overlay)
        shell = Adw.ToolbarView(content=self.stack)
        self.overlay.set_child(shell)
        title = Adw.ViewSwitcherTitle(stack=self.stack, title="TailShare")
        header = Adw.HeaderBar(title_widget=title)
        header.pack_start(button(self.refresh, icon="view-refresh-symbolic",
                                 tip=tr("Refresh devices and networks (Ctrl+R)"), style="flat"))
        self.network_button = button(lambda: self.stack.set_visible_child_name("network"),
                                     icon="network-offline-symbolic", tip=tr("Network"), style="flat")
        header.pack_end(self.network_button)
        shell.add_top_bar(header)
        bar = Adw.ViewSwitcherBar(stack=self.stack)
        title.bind_property("title-visible", bar, "reveal", GObject.BindingFlags.SYNC_CREATE)
        shell.add_bottom_bar(bar)
        self.send_ui()
        self.inbox_page, inbox = self.page("inbox", tr("Inbox"), "folder-download-symbolic")
        self.empty = Adw.StatusPage(title=tr("No transfers yet"), icon_name="folder-download-symbolic",
                                    description=tr("Requests from trusted devices will appear here."))
        self.partial_box = Gtk.Box(orientation=V)
        inbox.append(self.partial_box)
        inbox.append(self.empty)
        self.inbox = Gtk.Box(orientation=V, spacing=12)
        inbox.append(self.inbox)
        self.pair_ui()
        self.drive = Drive(self)
        self.network_ui()
        self.connect("close-request", self.close_bridge)
        self.disconnected()
        try:
            self.bridge = Bridge(backend, self.event)
            self.connect_to("")
        except OSError:
            self.connection.set_subtitle(tr("Could not start the local TailShare service"))
            self.stack.set_visible_child_name("network")

    def page(self, name, title, icon):
        box = Gtk.Box(orientation=V, spacing=22, margin_top=24, margin_bottom=24,
                      margin_start=16, margin_end=16)
        clamp = Adw.Clamp(maximum_size=680, tightening_threshold=490, child=box)
        scroll = Gtk.ScrolledWindow(child=clamp, hscrollbar_policy=Gtk.PolicyType.NEVER)
        return self.stack.add_titled_with_icon(scroll, name, title, icon), box

    def send_ui(self):
        _, page = self.page("send", tr("Transfer"), "mail-send-symbolic")
        page.set_margin_top(16)
        page.set_spacing(14)
        group = Adw.PreferencesGroup(title=tr("Recipient"))
        self.target = Adw.ComboRow(title=tr("Device"), use_subtitle=True)
        self.target_icon = Gtk.Image(icon_name="computer-symbolic")
        self.target.add_prefix(self.target_icon)
        self.target.connect("notify::selected", self.selected)
        self.manage = button(self.manage_peer, label=tr("Pairing"), tip=tr("Check device and trust settings"), style="flat")
        group.set_header_suffix(self.manage)
        group.add(self.target)
        page.append(group)
        self.selection = None
        self.selection_group = Adw.PreferencesGroup(visible=False)
        self.selection_row = row(tr("From Files"), icon="folder-symbolic")
        self.selection_row.add_suffix(button(self.discard_selection, icon="window-close-symbolic",
                                             tip=tr("Clear selection"), style="flat"))
        self.review_button = button(self.review_selection, label=tr("Review…"), style="suggested-action")
        self.selection_row.add_suffix(self.review_button)
        self.selection_group.add(self.selection_row)
        page.append(self.selection_group)
        self.guide = Adw.StatusPage()
        self.guide_action = button(self.follow_guide, style="suggested-action")
        self.guide_action.set_halign(Gtk.Align.CENTER)
        self.guide_action.add_css_class("pill")
        self.guide.set_child(self.guide_action)
        page.append(self.guide)
        self.compose = Gtk.Box(orientation=V, spacing=14)
        page.append(self.compose)
        files = Adw.PreferencesGroup(title=tr("Files"))
        for folder, title, icon, desc in [
            (False, tr("Files and photos"), "mail-attachment-symbolic", tr("One approval for all items")),
            (True, tr("Folder"), "folder-symbolic", tr("Entire folder without compression")),
        ]:
            item = row(title, desc, icon)
            choose = button(lambda f=folder: self.files(f), icon="go-next-symbolic", tip=tr("Choose"), style="flat")
            item.add_suffix(choose)
            item.set_activatable_widget(choose)
            files.add(item)
        clipboard = row(tr("Clipboard image"), tr("Preview and send as PNG"), "edit-paste-symbolic")
        preview = button(self.paste_image, icon="go-next-symbolic", tip=tr("Preview"), style="flat")
        clipboard.add_suffix(preview)
        clipboard.set_activatable_widget(preview)
        files.add(clipboard)
        self.compose.append(files)
        message = Adw.PreferencesGroup(title=tr("Message"))
        message.set_header_suffix(button(self.paste, label=tr("Paste from clipboard"), style="flat"))
        self.text = Gtk.TextView(wrap_mode=Gtk.WrapMode.WORD_CHAR, left_margin=14, right_margin=14,
                                 top_margin=12, bottom_margin=12, accepts_tab=False)
        self.text.update_property([Gtk.AccessibleProperty.LABEL], [tr("Message")])
        self.text.get_buffer().connect("changed", self.changed)
        area = Gtk.ScrolledWindow(child=self.text, min_content_height=84)
        card = Gtk.Overlay(child=area, overflow=Gtk.Overflow.HIDDEN)
        card.add_css_class("card")
        self.placeholder = Gtk.Label(label=tr("Write a message"), can_target=False,
                                     xalign=0, valign=Gtk.Align.START, margin_start=14, margin_top=12)
        self.placeholder.add_css_class("dim-label")
        card.add_overlay(self.placeholder)
        message.add(card)
        self.compose.append(message)
        controls = Gtk.Box(spacing=10)
        self.link = Gtk.CheckButton(label=tr("Link"), hexpand=True)
        controls.append(self.link)
        self.link.connect("toggled", lambda _: self.changed(self.text.get_buffer()))
        self.add_files = Gtk.MenuButton(valign=Gtk.Align.CENTER, icon_name="mail-attachment-symbolic",
                                        tooltip_text=tr("Send with attachments"), sensitive=False)
        self.add_files.add_css_class("circular")
        controls.append(self.add_files)
        self.send = button(self.send_text, label=tr("Send"), style="suggested-action")
        self.send.add_css_class("pill")
        self.send.set_sensitive(False)
        controls.append(self.send)
        self.compose.append(controls)
        self.draft_error = Gtk.Label(wrap=True, xalign=0, visible=False)
        self.draft_error.add_css_class("error")
        self.draft_error.add_css_class("caption")
        self.compose.append(self.draft_error)
        self.attach = Gtk.Box(orientation=V, spacing=4, sensitive=False)
        choices = Gtk.Popover(child=self.attach)
        self.add_files.set_popover(choices)
        def attach(folder):
            choices.popdown()
            self.files(folder, with_message=True)
        self.attach.append(button(lambda: attach(False), label=tr("With files…"), style="flat"))
        self.attach.append(button(lambda: attach(True), label=tr("With a folder…"), style="flat"))
        self.transfer = row(tr("Outgoing transfers"))
        self.transfer.add_suffix(button(lambda: self.confirm(tr("Cancel all"), tr("Remote deletion requires a connection and Partial v2."),
                                        tr("Cancel all"), lambda: self.post("discard-all", accepted=True)), label=tr("Cancel all")))
        transfers = Adw.PreferencesGroup(visible=False)
        transfers.add(self.transfer)
        self.transfers = transfers
        page.insert_child_after(transfers, group)
        self.resume_box = Gtk.Box(orientation=V)
        page.insert_child_after(self.resume_box, transfers)
        self.transfer.bind_property("visible", transfers, "visible", GObject.BindingFlags.SYNC_CREATE)
        self.transfer.set_visible(False)

    def follow_guide(self):
        if not self.session:
            self.stack.set_visible_child_name("network")
        else:
            self.manage_peer()

    def pair_ui(self):
        _, page = self.page("pair", tr("Trust"), "security-high-symbolic")
        self.identity = Adw.PreferencesGroup(title=tr("This device"))
        self.qr = qr_picture(tr("Pairing QR code"))
        self.identity.add(self.qr)
        self.qr.set_margin_top(12)
        self.self_row = row(tr("Device ID"))
        self.self_row.add_suffix(button(lambda: self.copy(self.session["fp"]), icon="edit-copy-symbolic",
                                        tip=tr("Copy fingerprint"), style="flat"))
        self.identity.add(self.self_row)
        page.append(self.identity)
        self.pair = Adw.PreferencesGroup(title=tr("Other device"),
            description=tr("Compare the fingerprints on both screens. Both devices must trust each other."))
        page.append(self.pair)
        load = row(tr("QR code"), tr("Open an image to verify"), "image-x-generic-symbolic")
        pick = button(self.scan, icon="document-open-symbolic", tip=tr("Open a QR code image"), style="flat")
        load.add_suffix(pick)
        load.set_activatable_widget(pick)
        self.pair.add(load)
        self.peer_id = Adw.EntryRow(title=tr("Device ID or lan:IPv4"))
        self.pin = Adw.EntryRow(title=tr("SHA-256 fingerprint or TailShare code"))
        self.pair.add(self.peer_id)
        self.pair.add(self.pin)
        self.trust = button(self.review, label=tr("Review and add…"), style="suggested-action")
        self.unpin = button(self.forget, label=tr("Revoke trust…"), style="destructive-action")
        actions = Gtk.Box(orientation=V, spacing=8, halign=Gtk.Align.CENTER, margin_top=16)
        for btn in (self.trust, self.unpin):
            btn.add_css_class("pill")
            actions.append(btn)
        self.pair.add(actions)
        self.pair_actions = actions
        self.peer_id.connect("changed", self.update_pair_actions)
        self.pin.connect("changed", self.update_pair_actions)
        self.update_pair_actions()

    def update_pair_actions(self, *_):
        peer = self.peer_id.get_text().strip()
        fp = self.pin.get_text().strip()
        trusted = next((p for p in self.peers if p.get("id") == peer and p.get("trusted")), None)
        self.unpin.set_visible(bool(trusted))
        valid = bool(PIN.fullmatch(fp.lower()) and re.fullmatch(r"[a-zA-Z0-9._:-]{1,132}", peer))
        self.trust.set_sensitive(fp.startswith("tailshare://") or
                                 (valid and (not trusted or trusted.get("fp") != fp.lower())))

    def network_ui(self):
        _, page = self.page("network", tr("Network"), "network-wired-symbolic")
        group = Adw.PreferencesGroup(title=tr("Connection"))
        self.connection = row("TailShare", icon="network-transmit-receive-symbolic")
        group.add(self.connection)
        tail = row("Tailscale", tr("Use the installed service"), "network-vpn-symbolic")
        self.connect_tail = button(lambda: self.switch(""), label=tr("Connect"))
        tail.add_suffix(self.connect_tail)
        self.tail_active = Gtk.Image(icon_name="object-select-symbolic", tooltip_text=tr("Connected"), visible=False)
        self.tail_active.add_css_class("accent")
        tail.add_suffix(self.tail_active)
        group.add(tail)
        page.append(group)
        self.lan = Adw.PreferencesGroup(title=tr("Local network"),
            description=tr("Choose a private IPv4 address. Devices on the subnet can discover your name and "
                           "LAN fingerprint. Uses TCP 28116 and UDP 28117."))
        page.append(self.lan)
        features = Adw.PreferencesGroup()
        features.add(self.drive.toggle)
        self.tools = None
        self.open_tools = row(tr("Tools"), icon="applications-utilities-symbolic")
        self.open_tools.add_suffix(Gtk.Image(icon_name="go-next-symbolic"))
        self.open_tools.set_activatable(True)
        self.open_tools.connect("activated", self.show_tools)
        features.add(self.open_tools)
        self.mcp_enabled = False
        self.mcp_config = ""
        self.mcp_pending = None
        self.file_choosers = 0
        self.mcp = row(tr("MCP access"), icon="utilities-system-monitor-symbolic")
        self.mcp_copy = button(self.copy_mcp, icon="edit-copy-symbolic", tip=tr("Copy JSON"))
        self.mcp_action = button(self.toggle_mcp, label=tr("Enable…"))
        self.mcp.add_suffix(self.mcp_copy)
        self.mcp.add_suffix(self.mcp_action)
        features.add(self.mcp)
        self.set_mcp(False)
        page.append(features)
        limits = Adw.PreferencesGroup(title=tr("Profile limits"),
            description=tr("Applies to all outgoing files combined. Set to 0 for unlimited speed."))
        self.quota = Adw.SpinRow.new_with_range(1, 8 << 20, 1)
        self.quota.set_title(tr("Inbox, MiB"))
        self.rate = Adw.SpinRow.new_with_range(0, 1 << 30, 64)
        self.rate.set_title(tr("Upload, KiB/s"))
        self.streams = Adw.SpinRow.new_with_range(0, 32, 1)
        self.streams.set_title(tr("Streams (0 = automatic)"))
        self.compression = Adw.SwitchRow(title=tr("Block compression (enable on both devices)"))
        self.eco = Adw.SwitchRow(title=tr("Low power mode"),
                                 subtitle=tr("Use up to two streams and disable compression."))
        limits.add(self.quota)
        limits.add(self.rate)
        limits.add(self.streams)
        limits.add(self.compression)
        self.compression.connect("notify::active", self.update_limits)
        self.quic = Adw.SwitchRow(title=tr("QUIC transport"), subtitle=tr("Requires Tailscale."))
        self.prehash = Adw.SwitchRow(title=tr("Calculate SHA-256 before sending"),
                                     subtitle=tr("Reads the entire file before starting the transfer."))
        for setting in (self.quic, self.prehash):
            limits.add(setting)
            setting.connect("notify::active", self.update_limits)
        limits.add(self.eco)
        for setting in self.drive.controls:
            limits.add(setting)
        self.apply = button(self.apply_limits, label=tr("Apply…"), style="suggested-action")
        limits.set_header_suffix(self.apply)
        self.eco.connect("notify::active", self.update_limits)
        for spin in (self.quota, self.rate, self.streams):
            spin.connect("notify::value", self.update_limits)
        page.append(limits)
        self.limits = limits
        language = Adw.PreferencesGroup(description=tr("Language changes apply next time you open TailShare."))
        self.language = Adw.ComboRow(title=tr("Language"), model=Gtk.StringList.new(
            [tr("System"), "English", "Русский"]))
        self.language.add_prefix(Gtk.Image(icon_name="preferences-desktop-locale-symbolic"))
        self.language_choice = load_choice()
        self.language.set_selected(OPTIONS.index(self.language_choice))
        self.language.connect("notify::selected", self.change_language)
        language.add(self.language)
        page.append(language)
        note = Gtk.Label(label=tr("Keep the app open while receiving."), wrap=True)
        note.add_css_class("dim-label")
        page.append(note)

    def mcp_session(self):
        value = (self.session or {}).get("mcpSession")
        return value if isinstance(value, str) and re.fullmatch(r"[a-fA-F0-9]{32}", value) else None

    def set_mcp(self, enabled, config="", error="", options=None):
        self.mcp_grants = {k for k in MCP_GRANTS if enabled and not error
                           and isinstance(options, dict) and options.get(k) == "1"}
        if self.mcp_pending and MCP_ACTIONS[self.mcp_pending.action][0] not in self.mcp_grants:
            self.mcp_pending.expire()
        self.mcp_enabled = enabled
        self.mcp_config = config if enabled and not error and isinstance(config, str) else ""
        self.mcp.set_sensitive(enabled or bool(self.mcp_session()))
        self.mcp_action.set_label(tr("Disable") if enabled else tr("Enable…"))
        self.mcp_copy.set_visible(bool(self.mcp_config))
        if error == "cleanup":
            self.toast(tr("MCP stopped, but the temporary key may remain on disk."))
        if error:
            self.mcp.set_subtitle(tr("MCP setup failed. Try again."))
        elif enabled:
            access = [tr("Transfer and queue counts")] + [v for k, v in MCP_GRANTS.items() if k in self.mcp_grants]
            self.mcp.set_subtitle("\n".join(access + [
                tr("On for this session. Install tailshare-mcp alongside TailShare or update the full path in the JSON. Keep the configuration private.")]))
        else:
            self.mcp.set_subtitle(tr("Allow diagnostics and optional transfer controls. Requires the separate tailshare-mcp program."))

    def copy_mcp(self):
        if self.session and self.mcp_config:
            self.copy(self.mcp_config)

    def toggle_mcp(self):
        if not self.session:
            return
        if self.mcp_enabled:
            self.post("mcp-disable")
            return
        session = self.mcp_session()
        if not session:
            return
        dialog = Adw.AlertDialog(heading=tr("Allow MCP access?"), body=tr(
            "Any app with the temporary key can read transfer and queue counts until you disable MCP or end this session. Optional permissions allow reading the listed details immediately. Each action needs your approval."))
        box = Gtk.Box(orientation=V, spacing=8)
        checks = {}
        for key, text in MCP_GRANTS.items():
            label = Gtk.Label(label=text, wrap=True, xalign=0, max_width_chars=42)
            checks[key] = Gtk.CheckButton(child=label)
            box.append(checks[key])
        dialog.set_extra_child(box)
        dialog.add_response("no", tr("Cancel"))
        dialog.add_response("yes", tr("Enable"))
        dialog.set_default_response("no")
        dialog.set_close_response("no")
        generation = self.generation

        def enable(_, response):
            if (response == "yes" and generation == self.generation and
                    session == self.mcp_session() and not self.mcp_enabled):
                options = {k: "1" for k, check in checks.items() if check.get_active()}
                self.post("mcp-enable", accepted=True, value=session, options=options)

        dialog.connect("response", enable)
        dialog.present(self)

    def request_mcp(self, e):
        if not re.fullmatch("[0-9a-f]{32}", e.get("id", "")):
            return
        action = e.get("action")
        if (not self.mcp_session() or not isinstance(action, str) or action not in MCP_ACTIONS
                or MCP_ACTIONS[action][0] not in self.mcp_grants
                or not PIN.fullmatch(e.get("fp", "")) or not e.get("peer")
                or (action == "file" and e.get("value"))
                or (action != "file" and not e.get("value"))
                or self.mcp_pending or self.file_choosers or self.get_visible_dialog()):
            self.post("mcp-decision", id=e["id"], accepted=False)
            return
        self.mcp_pending = MCPApproval(self, e)
        self.mcp_pending.dialog.present(self)

    def show_tools(self, *_):
        if self.session and self.session.get("tools") and self.tools is None:
            self.tools = Tools(self)
            self.tools.dialog.present(self)

    def change_language(self, combo, *_):
        choice = OPTIONS[combo.get_selected()]
        if choice == self.language_choice:
            return
        try:
            save_choice(choice)
        except OSError:
            combo.set_selected(OPTIONS.index(self.language_choice))
            self.toast(tr("Could not save the language preference"))
            return
        self.language_choice = choice
        self.toast(tr("Language changes apply next time you open TailShare."))

    def update_limits(self, *_):
        self.compression.set_sensitive(not self.eco.get_active())
        rate = int(self.rate.get_value())
        valid = rate == 0 or rate >= 64
        if valid:
            self.rate.remove_css_class("error")
        else:
            self.rate.add_css_class("error")
        self.apply.set_tooltip_text(None if valid else tr("At least 64 KiB/s or 0 for unlimited speed"))
        dirty = self.session and (int(self.quota.get_value()) != self.session.get("quota", 8 << 30) >> 20
                                  or rate != self.session.get("rate", 0) >> 10
                                  or int(self.streams.get_value()) != self.session.get("streams", 0)
                                  or self.prehash.get_active() != self.session.get("prehash", False)
                                  or (self.quic.get_sensitive() and self.quic.get_active() != self.session.get("quic", False))
                                  or self.compression.get_active() != self.session.get("compression", False)
                                  or any(self.session.get(key, 0) != value
                                         for key, value in self.drive.settings().items())
                                  or self.eco.get_active() != self.session.get("eco", False))
        self.apply.set_sensitive(bool(dirty and valid))

    def update_network(self):
        connected = bool(self.session)
        ip = self.session.get("ip", "") if connected else ""
        self.network_button.set_icon_name("network-offline-symbolic" if not connected else
                                          "network-wired-symbolic" if ip else "network-vpn-symbolic")
        self.network_button.set_tooltip_text(tr("Not connected") if not connected else
                                             tr("Connected · ") + ("Tailscale + LAN" if ip.startswith("auto:") else "LAN " + ip if ip else "Tailscale"))
        if connected:
            self.network_button.add_css_class("accent")
        else:
            self.network_button.remove_css_class("accent")
        self.tail_active.set_visible(connected and not ip)
        self.connect_tail.set_visible(not self.tail_active.get_visible())
        for address, action, active in self.lan_actions:
            active.set_visible(address == ip)
            action.set_visible(address != ip)

    def apply_limits(self):
        quota, rate = int(self.quota.get_value()), int(self.rate.get_value())
        if 0 < rate < 64:
            self.toast(tr("Minimum speed is 64 KiB/s"))
            return
        streams, eco = int(self.streams.get_value()), self.eco.get_active()
        self.confirm(tr("Change limits?"),
                     tr("Applying these settings reconnects TailShare. Active transfers will stop, "
                        "and your draft and session history will be cleared."),
                     tr("Apply"), lambda: self.post("settings", quota=quota << 20, rate=rate << 10,
                                                    streams=streams, eco=eco, compression=self.compression.get_active(),
                                                    quic=self.quic.get_sensitive() and self.quic.get_active(),
                                                    prehash=self.prehash.get_active(), **self.drive.settings()))

    def close_bridge(self, *_):
        self.generation += 1
        if self.mcp_pending:
            self.mcp_pending.expire()
        self.stop_timer()
        if self.bridge:
            self.bridge.close(background=True)
            self.bridge = None
        self.cleanup_images()
        return False

    def toast(self, text):
        self.overlay.add_toast(Adw.Toast(title=GLib.markup_escape_text(plain(text)[:300]), timeout=4))

    def post(self, cmd, **fields):
        if not self.bridge or not self.bridge.post(cmd, **fields):
            self.toast(tr("Could not queue the command. Check the data size and connection."))
            return False
        return True

    def disconnected(self, *, preserve_mcp=False):
        self.generation += 1
        self.session = None
        if self.mcp_pending:
            self.mcp_pending.expire()
        self.mcp_grants = set()
        if not preserve_mcp:
            self.set_mcp(False)
        self.open_tools.set_visible(False)
        if self.tools:
            self.tools.clear_output()
            self.tools.dialog.force_close()
            self.tools = None
        self.drive.reset()
        self.self_row.set_title(tr("Device ID"))
        self.self_row.set_subtitle("")
        self.link.set_active(False)
        self.text.get_buffer().set_text("")
        self.limits.set_sensitive(False)
        for item in self.outgoing.values():
            self.transfers.remove(item)
        self.outgoing.clear()
        for box in (self.partial_box, self.resume_box):
            while box.get_first_child():
                box.remove(box.get_first_child())
        self.stop_timer()
        self.pending.clear()
        self.history.clear()
        self.redraw_inbox()
        self.clear_pair()
        self.qr.set_paintable(None)
        self.identity.set_sensitive(False)
        self.pair.set_sensitive(False)
        self.connection.set_subtitle(tr("Disconnected"))
        self.connection.set_tooltip_text(None)
        self.update_network()
        self.update_limits()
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
        self.connection.set_subtitle(tr("Connecting…"))
        self.post("connect", ip=ip)

    def switch(self, ip):
        if ip.startswith("auto:"):
            self.confirm(tr("Switch networks?"), tr("Auto prefers LAN and keeps Tailscale. This subnet will see your device name and profile fingerprint. Active transfers will stop."),
                         tr("Switch"), lambda: self.connect_to(ip))
        elif self.session:
            self.confirm(tr("Switch networks?"), tr("Active transfers will stop. Each network has its own trust settings."),
                         tr("Switch"), lambda: self.connect_to(ip))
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
        dialog.add_response("no", tr("Cancel"))
        dialog.add_response("yes", yes)
        dialog.set_default_response("no")
        dialog.set_close_response("no")
        dialog.connect("response", lambda _, r: fn() if r == "yes" and version == self.generation else None)
        dialog.present(self)

    def set_peers(self, peers):
        self.drive.set_peers(peers)
        if self.tools:
            self.tools.set_peers(peers)
        old = self.current()
        self.peers = peers
        labels = []
        for p in peers:
            label = plain(p["name"] or p["id"])
            if label != p["id"]:
                label += " · " + plain(p["id"])
            if not p["trusted"]:
                label += tr(" · Pairing required")
            elif not p["online"]:
                label += tr(" · Offline")
            if p.get("route") and p["online"]:
                label += " · " + p["route"]
            labels.append(label)
        idx = next((i for i, p in enumerate(peers)
                    if old and p["id"] == old["id"] and p.get("fp") == old.get("fp")), None)
        stale = bool(self.reselect or (old and idx is None))
        if old and idx is None:
            self.text.get_buffer().set_text("")
        if stale:
            # Adw.ComboRow ignores INVALID_LIST_POSITION when populated.
            # Keep its forced first item empty until an explicit selection.
            labels.insert(0, tr("Choose a recipient"))
            self.peers = [{}] + peers
        self.target.set_model(Gtk.StringList.new(labels or [tr("No devices found") if self.session else tr("Not connected")]))
        self.target.set_selected(0 if stale else (idx or 0))
        self.reselect = stale
        self.target.set_sensitive(bool(peers))
        self.selected()
        self.update_pair_actions()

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
        ready = bool(self.recipient())
        self.compose.set_sensitive(ready)
        self.compose.set_visible(ready)
        self.review_button.set_sensitive(ready)
        self.manage.set_sensitive(bool(self.session))
        current = self.current()
        online = bool(current.get("online"))
        if ready and online:
            self.target_icon.add_css_class("accent")
        else:
            self.target_icon.remove_css_class("accent")
        if not current:
            icon = "computer-symbolic"
        elif not ready:
            icon = "security-low-symbolic"
        else:
            icon = "channel-secure-symbolic" if online else "network-offline-symbolic"
        self.target_icon.set_from_icon_name(icon)
        self.target.set_title(tr("Trusted device") if ready else tr("Device"))
        self.guide.set_visible(not ready)
        if ready:
            return
        self.guide_action.set_visible(True)
        if not self.session:
            self.guide.set_icon_name("network-offline-symbolic")
            self.guide.set_title(tr("Not connected"))
            self.guide.set_description(tr("Choose Tailscale or a local network."))
            self.guide_action.set_label(tr("Choose network"))
        elif not current and any(self.peers):
            self.guide.set_icon_name("computer-symbolic")
            self.guide.set_title(tr("Choose a recipient"))
            self.guide.set_description(tr("Select a device from the list above."))
            self.guide_action.set_visible(False)
        else:
            self.guide.set_icon_name("security-high-symbolic")
            self.guide.set_title(tr("Pair your devices") if current else tr("Add a device"))
            self.guide.set_description(tr("Compare the fingerprints on both devices before your first transfer."))
            self.guide_action.set_label(tr("Go to pairing"))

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
            self.toast(tr("Check the ID and the full SHA-256 fingerprint"))
            return
        def trust():
            self.peer_id.set_text(peer)
            self.pin.set_text(fp)
            self.post("pin", id=peer, fp=fp)
        self.confirm(tr("Trust this device?"),
                     tr("{peer}\n\nCompare every group of letters and digits with the other screen.\n\n{fingerprint}",
                        peer=peer, fingerprint=fp_display(fp)),
                     tr("Trust device"), trust)

    def forget(self):
        peer = self.peer_id.get_text().strip()
        if any(p and p["id"] == peer and p["trusted"] for p in self.peers):
            self.confirm(tr("Revoke trust?"), plain(peer), tr("Revoke"), lambda: self.post("unpin", id=peer))

    def copy(self, value):
        self.get_clipboard().set(value)
        self.toast(tr("Copied"))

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
                    self.toast(tr("Use text up to 64 KiB"))
            except GLib.Error:
                self.toast(tr("No text on the clipboard"))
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
            self.toast(tr("Choose an image up to 32 megapixels"))
            return
        version = self.generation
        dialog = Adw.AlertDialog(heading=tr("Send this image?"), body=plain(peer["id"]), body_use_markup=False)
        dialog.set_extra_child(Gtk.Picture(paintable=texture, height_request=160, can_shrink=True))
        dialog.add_response("no", tr("Cancel"))
        dialog.add_response("yes", tr("Send"))
        dialog.set_default_response("no")
        dialog.set_close_response("no")
        def submit(_, response):
            if response != "yes" or version != self.generation or self.recipient() != peer:
                return
            if self.encoding_image or len(self.staged) >= 4:
                self.toast(tr("Wait for the previous images to finish processing"))
                return
            self.encoding_image = True

            def ready(folder):
                self.encoding_image = False
                if folder is None:
                    if version == self.generation:
                        self.toast(tr("Could not prepare a PNG of up to 64 MiB"))
                    return GLib.SOURCE_REMOVE
                path = str(Path(folder.name) / "Clipboard.png")
                if (version == self.generation and self.recipient() == peer and
                        self.post("clipboard-image", value=path, **peer)):
                    self.staged[path] = folder
                else:
                    folder.cleanup()
                return GLib.SOURCE_REMOVE

            def encode():
                # Gdk.Texture is immutable. Keep widgets and consent checks on the GTK loop.
                folder = None
                try:
                    data = texture.save_to_png_bytes()
                    if not data or data.get_size() > 64 << 20:
                        raise ValueError()
                    folder = tempfile.TemporaryDirectory(prefix="TailShare-")
                    (Path(folder.name) / "Clipboard.png").write_bytes(data.get_data())
                except (OSError, ValueError, GLib.Error):
                    if folder:
                        folder.cleanup()
                    folder = None
                GLib.idle_add(ready, folder)

            threading.Thread(target=encode, daemon=False).start()
        dialog.connect("response", submit)
        dialog.present(self)

    def open_link(self, value):
        scheme = link_scheme(value)
        if not scheme:
            self.toast(tr("Could not verify the link"))
            return
        apps = [app for app in Gio.AppInfo.get_all_for_type("x-scheme-handler/" + scheme)
                if app.supports_uris() and app.get_id()]
        saved = preference(scheme)
        picker = Adw.ComboRow(title=tr("Open with"), use_subtitle=True)
        picker.set_model(Gtk.StringList.new([tr("System default")] + [plain(a.get_display_name()) for a in apps]))
        picker.set_selected(next((i for i, app in enumerate(apps, 1) if app.get_id() == saved), 0))
        choices = Adw.PreferencesGroup()
        choices.add(picker)
        remember = Adw.SwitchRow(title=tr("Remember this choice for {scheme} in TailShare", scheme=scheme))
        choices.add(remember)
        # Plain text, with the entire URL accessible before opening.
        preview = Gtk.Label(label=value, selectable=True, wrap=True,
                            wrap_mode=Pango.WrapMode.WORD_CHAR, max_width_chars=42, xalign=0)
        box = Gtk.Box(orientation=V, spacing=12)
        box.append(Gtk.ScrolledWindow(child=preview, max_content_height=180, propagate_natural_height=True,
                                      hscrollbar_policy=Gtk.PolicyType.NEVER))
        box.append(choices)
        dialog = Adw.AlertDialog(heading=tr("Open this link?"))
        dialog.set_extra_child(box)
        dialog.add_response("no", tr("Cancel"))
        dialog.add_response("yes", tr("Open"))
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
                if DESKTOP_LANGUAGE is None:
                    ctx.unsetenv("LANGUAGE")
                else:
                    ctx.setenv("LANGUAGE", DESKTOP_LANGUAGE)
                if idx:
                    apps[idx - 1].launch_uris([value], ctx)
                else:
                    Gio.AppInfo.launch_default_for_uri(value, ctx)
            except GLib.Error:
                self.toast(tr("No suitable app found or the app failed to launch"))
                return
            if remember.get_active():
                try:
                    preference(scheme, apps[idx - 1].get_id() if idx else "")
                except (OSError, GLib.Error):
                    self.toast(tr("Could not save your choice"))
        dialog.connect("response", launch)
        dialog.present(self)

    def changed(self, buf):
        count = buf.get_char_count()
        link = self.link.get_active()
        self.placeholder.set_label(tr("Paste a link") if link else tr("Write a message"))
        self.placeholder.set_visible(count == 0)
        error = ""
        if count:
            if link:
                if count > 16384 or not link_scheme(buf.get_text(*buf.get_bounds(), False)):
                    error = tr("Enter a supported link up to 16 KiB, such as https://example.org.")
            # A Unicode code point occupies at most four UTF-8 bytes.
            elif count > 65536 or (count > 16384 and len(buf.get_text(*buf.get_bounds(), False).encode()) > 65536):
                error = tr("Maximum text size is 64 KiB.")
        self.draft_error.set_label(error)
        self.draft_error.set_visible(bool(error))
        for control in (self.send, self.attach, self.add_files):
            control.set_sensitive(bool(count and not error))

    def draft(self):
        buf = self.text.get_buffer()
        value = buf.get_text(*buf.get_bounds(), False)
        if not value:
            return None
        if self.link.get_active():
            if not link_scheme(value):
                self.toast(tr("Enter an HTTP(S), tg, discord, spotify, zoommtg or steam link up to 16 KiB"))
                return None
            return {"kind": "link", "value": value}
        if len(value.encode()) > 65536 or "\x00" in value:
            self.toast(tr("Maximum text size is 64 KiB, with no null characters"))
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
        self.file_choosers += 1
        def done(source, result):
            self.file_choosers -= 1
            try:
                f = getattr(source, method + "_finish")(result)
                if version != self.generation:
                    return
                paths = [item.get_path() for item in f] if method == "open_multiple" else [f.get_path()]
                if len(paths) > 4096 or not all(paths) or len(json.dumps(paths, ensure_ascii=False).encode()) > 500 << 10:
                    self.toast(tr("Choose up to 4,096 local files with paths totaling up to 500 KiB"))
                    return
                callback(paths)
            except UnicodeError:
                self.toast(tr("Choose paths encoded in UTF-8"))
            except GLib.Error as err:
                if err.code != Gtk.DialogError.DISMISSED:
                    self.toast(tr("Could not select the local file"))
        getattr(dialog, method)(self, None, done)

    def discard_selection(self):
        self.selection = None
        self.selection_group.set_visible(False)

    def stage_files(self, files):
        if self.selection:
            self.toast(tr("Send or clear the previous selection first"))
            return False
        try:
            self.selection = local_paths(files)
        except ValueError:
            self.toast(tr("Choose up to 4,096 local files or folders without control characters"))
            return False
        # A file-manager request never inherits the current destination.
        self.reselect = True
        self.set_peers([p for p in self.peers if p])
        paths = self.selection
        self.selection_row.set_subtitle(tr("Items selected — {count} · {name}",
                                           count=len(paths), name=Path(paths[0]).name[:80]))
        self.selection_group.set_visible(True)
        self.stack.set_visible_child_name("send")
        return True

    def review_selection(self):
        paths = self.selection
        peer = self.recipient()
        if not paths or not peer:
            self.toast(tr("Choose a trusted device under Recipient"))
            return
        try:
            snapshot = selection_info(paths)
        except (ValueError, OSError, RuntimeError):
            self.toast(tr("Check file availability. Symbolic links and special files are not allowed."))
            return
        folders = sum(info[0] for info in snapshot)
        details = tr("Recipient — {peer}\nFiles — {files} · folders — {folders}",
                     peer=plain(peer["id"]), files=len(paths) - folders, folders=folders)
        if folders:
            details += tr("\nFolders will be sent with all their contents.")
        preview = "\n".join((tr("Folder · ") if info[0] else file_hint(path)) + path
                            for path, info in zip(paths, snapshot))

        def enqueue():
            if self.selection is not paths or self.recipient() != peer:
                self.toast(tr("Recipient or selection changed. Review again."))
                return
            try:
                unchanged = snapshot == selection_info(paths)
            except (ValueError, OSError, RuntimeError):
                unchanged = False
            if not unchanged:
                self.toast(tr("Files changed. Review the selection again."))
                return
            if len(paths) == 1:
                ok = self.post("folder" if folders else "file", value=paths[0], **peer)
            else:
                ok = self.post("selection" if folders else "files", paths=paths, **peer)
            if ok:
                self.discard_selection()

        self.confirm(tr("Send selection?"), details, tr("Send"), enqueue, preview=preview)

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
                names.append((tr("Folder · ") if folder else file_hint(name)) + plain(name))
            if len(paths) > 5:
                names.append(tr("And {count} more", count=len(paths) - 5))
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
                    self.toast(tr("Shorten the message or choose fewer files. A bundle can hold up to 4,096 items."))
                    return
                generated = f"001-{part['kind']}.txt"
                if any(Path(p).name.casefold() == generated for p in paths):
                    self.toast(tr("The name {name} is already in use. Rename the attachment.", name=generated))
                    return
                details += f"\n{KINDS[part['kind']]} · {generated}"
                content = tr("link") if part["kind"] == "link" else tr("text")
                attachment = tr("the entire folder") if folder else tr("files")
                title = tr("Send {content} and {attachment}?", content=content, attachment=attachment)
                self.confirm(title, details, tr("Send together"), enqueue, preview=part["value"])
            else:
                self.confirm(tr("Send the entire folder?") if folder else tr("Send files?"),
                             details, tr("Send"), enqueue)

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

    def partial_row(self, event, outgoing):
        fields = {"id": event["id"]}
        if outgoing:
            fields["outgoing"] = True

        def discard():
            self.confirm(tr("Cancel transfer"), tr("Remote deletion requires a connection and Partial v2."),
                         tr("Delete"), lambda: self.post("discard", accepted=True, **fields))

        can_pause = event.get("kind") in ("file", "image", "batch")
        return TransferRow(lambda: self.post("pause" if can_pause else "cancel", **fields),
                           discard if can_pause else None)

    def recovery(self, items, sending):
        box = self.resume_box if sending else self.partial_box
        while box.get_first_child():
            box.remove(box.get_first_child())
        if not sending:
            self.empty.set_visible(not items and not self.pending and not self.history)
        if not items:
            return
        group = Adw.PreferencesGroup(title=tr("Resume sending") if sending else tr("Partial downloads"))
        if not sending:
            group.set_description(tr("Send the same selection again to resume."))
        for job in items:
            key, name = job["id"], job["name"]
            if sending:
                peer = job.get("peer", "")
                r = row(name, peer)
                r.add_suffix(button(lambda k=key: self.post("dismiss", id=k), icon="window-close-symbolic",
                                    tip=tr("Dismiss"), style="flat"))
                r.add_suffix(button(lambda k=key, n=name, p=peer: self.confirm(tr("Send again?"), n + "\n" + p,
                                    tr("Resume"), lambda: self.post("resume", id=k)), label=tr("Resume")))
            else:
                r = row(name, size_text(job["done"]) + " / " + size_text(job["total"]))
                r.add_suffix(button(lambda k=key, n=name: self.confirm(tr("Delete partial download?"), n,
                                    tr("Delete"), lambda: self.post("discard-partial", id=k, accepted=True)),
                                    icon="user-trash-symbolic", tip=tr("Delete"), style="flat"))
            group.add(r)
        box.append(group)

    def inbox_row(self, e):
        ident = e["id"]
        amount = size_text(e.get("total", 0))
        icons = {"batch": "folder-symbolic", "file": "text-x-generic-symbolic",
                 "image": "image-x-generic-symbolic", "link": "insert-link-symbolic",
                 "text": "insert-text-symbolic"}
        hint = file_hint(e.get("name", "")) if e["kind"] == "file" else ""
        item = row(title_of(e), f"{hint}{e['peer']} · {amount}", icons.get(e.get("kind")))
        if e["type"] == "offer":
            item.add_suffix(button(lambda i=ident: self.post("reject", id=i), icon="window-close-symbolic",
                                   tip=tr("Decline"), style="flat"))
            item.add_suffix(button(lambda i=ident: self.post("accept", id=i),
                                   label=tr("Accept"), style="suggested-action"))
        return item

    def redraw_inbox(self):
        if self.tools:
            self.tools.update_requests()
        self.progress.clear()
        while self.inbox.get_first_child():
            self.inbox.remove(self.inbox.get_first_child())
        self.inbox_page.set_badge_number(len(self.pending))
        self.inbox_page.set_needs_attention(any(e["type"] == "offer" for e in self.pending.values()))
        self.empty.set_visible(not self.pending and not self.history and not self.partial_box.get_first_child())
        for e in [*self.pending.values(), *self.history]:
            ident = e["id"]
            group = Adw.PreferencesGroup()
            if e["type"] == "progress":
                item = self.partial_row(e, False)
                self.progress[ident] = item
                self.update_transfer(item, e)
                group.add(item)
                self.inbox.append(group)
                continue
            item = self.inbox_row(e)
            if e["type"] == "offer":
                group.add(item)
                self.inbox.append(group)
                continue
            if e["kind"] in ("text", "link"):
                if e["kind"] == "link" and link_scheme(e["value"]):
                    item.add_suffix(button(lambda v=e["value"]: self.open_link(v), label=tr("Open…")))
                item.add_suffix(button(lambda v=e["value"]: self.copy(v), icon="edit-copy-symbolic",
                                       tip=tr("Copy"), style="flat"))
                label = Gtk.Label(label=e["value"], selectable=True, wrap=True, wrap_mode=Pango.WrapMode.WORD_CHAR, xalign=0,
                                  margin_start=12, margin_end=12, margin_bottom=12, margin_top=12)
                group.add(item)
                group.add(label)
                self.inbox.append(group)
                continue
            else:
                item.add_suffix(button(lambda i=ident: self.save(i), label=tr("New folder…") if e["kind"] == "batch" else tr("Save a copy…")))
            group.add(item)
            self.inbox.append(group)

    def event(self, e):
        if not isinstance(e, dict) or not isinstance(e.get("type"), str):
            return
        kind = e["type"]
        if any(not isinstance(e[k], str) for k in ("value", "id", "fp", "qr", "self", "ip", "peer") if k in e):
            return
        if kind in ("pair", "offer", "received", "progress", "expired", "cancelled", "failed",
                    "started", "hashing", "finished") and not e.get("id"):
            return
        if kind == "pair" and not e.get("fp"):
            return
        if kind == "ready" and not all(k in e for k in ("self", "fp", "qr")):
            return
        if any(not isinstance(e[k], list) or not all(isinstance(item, dict) for item in e[k])
               for k in ("items", "tools", "peers") if e.get(k) is not None):
            return
        if kind == "clipboard-imported":
            # Never remove a path provided by the helper. Only close our own temp dirs.
            folder = self.staged.pop(e.get("value"), None)
            if folder:
                folder.cleanup()
        elif kind == "auto-state" and self.session and not e.get("ip"):
            self.session["ip"] = ""
            self.connection.set_subtitle("Tailscale")
            self.update_network()
        elif kind == "interfaces":
            if not isinstance(e.get("ips"), list) or not all(isinstance(ip, str) for ip in e["ips"]):
                return
            for item in self.addresses:
                self.lan.remove(item)
            self.addresses = []
            self.lan_actions = []
            for ip in e["ips"]:
                item = row(ip, icon="network-wired-symbolic")
                action = button(lambda i=ip: self.switch(i), label=tr("Enable LAN"))
                active = Gtk.Image(icon_name="object-select-symbolic", tooltip_text=tr("Connected"))
                active.add_css_class("accent")
                if ip in (e.get("auto") or []):
                    item.add_suffix(button(lambda i=ip: self.switch("auto:" + i), label=tr("Auto")))
                item.add_suffix(action)
                item.add_suffix(active)
                self.lan_actions.append((ip, action, active))
                self.lan.add(item)
                self.addresses.append(item)
            self.update_network()
        elif kind in ("partials", "resumable") and self.session:
            self.recovery(e.get("items") or [], kind == "resumable")
        elif kind == "tool" and self.tools:
            self.tools.event(e)
        elif kind == "drive" and self.session:
            self.drive.event(e)
        elif kind == "mcp" and self.session:
            if "mcpSession" in e:
                if self.mcp_pending and self.mcp_session() != e["mcpSession"]:
                    self.mcp_pending.expire()
                self.session["mcpSession"] = e["mcpSession"]
            if isinstance(e.get("enabled"), bool):
                self.set_mcp(e["enabled"], e.get("config"), e.get("error"), e.get("options"))
        elif kind == "mcp-confirm" and self.session:
            self.request_mcp(e)
        elif kind == "mcp-expired" and self.mcp_pending and e.get("id") == self.mcp_pending.id:
            self.mcp_pending.expire()
        elif kind == "ready":
            self.disconnected(preserve_mcp=True)
            self.session = e
            self.mcp.set_sensitive(self.mcp_enabled or bool(self.mcp_session()))
            if self.mcp_enabled:
                self.post("mcp-status")
            self.open_tools.set_visible(bool(e.get("tools")))
            self.quic.set_sensitive(e.get("quicAvailable", True) and (not e.get("ip") or e["ip"].startswith("auto:")))
            self.quic.set_active(self.quic.get_sensitive() and e.get("quic", False))
            self.prehash.set_active(e.get("prehash", False))
            self.drive.restore()
            self.selected()
            self.limits.set_sensitive(True)
            self.quota.set_value(e.get("quota", 8 << 30) >> 20)
            self.rate.set_value(e.get("rate", 0) >> 10)
            self.streams.set_value(e.get("streams", 0))
            self.compression.set_active(e.get("compression", False))
            self.eco.set_active(e.get("eco", False))
            self.update_network()
            self.update_limits()
            self.identity.set_sensitive(True)
            self.pair.set_sensitive(True)
            self.self_row.set_title(plain(e["self"]))
            self.self_row.set_subtitle(fp_display(e["fp"]))
            show_qr(self.qr, e["qr"])
            route = e.get("ip") or "Tailscale"
            if route.startswith("auto:"):
                route = "Tailscale + LAN · " + route[5:]
            self.connection.set_subtitle(plain(route + " · " + e["self"]))
            self.stack.set_visible_child_name("send")
        elif kind == "peers":
            if self.session:
                peers = e.get("peers") or []
                if all(isinstance(p.get("id"), str) and isinstance(p.get("name"), str)
                       and isinstance(p.get("trusted"), bool) and isinstance(p.get("online"), bool)
                       and isinstance(p.get("fp", ""), str) for p in peers):
                    self.set_peers(peers)
        elif kind == "pair" and self.session:
            self.confirm_pin(e["id"], e["fp"])
        elif kind in ("error", "status"):
            if not self.session:
                self.connection.set_subtitle(plain(service_message(e)))
                self.connection.set_tooltip_text(plain(e["message"]) if e["message"].startswith(
                    "Failed to connect to local Tailscale daemon for ") else None)
                self.stack.set_visible_child_name("network")
            waiting = e["message"] == "Отправка…"
            self.transfer.set_visible(waiting or bool(self.outgoing))
            self.transfer.set_subtitle(tr("Waiting for recipient") if waiting and not self.outgoing else "")
            if not waiting:
                self.changed(self.text.get_buffer())
                self.toast(service_message(e))
        elif kind == "disconnected":
            self.disconnected()
            self.stack.set_visible_child_name("network")
        elif kind == "closed":
            self.cleanup_images()
            self.disconnected()
            self.stack.set_visible_child_name("network")
            self.toast(tr("The local service has stopped"))
        elif kind == "finished" and e.get("outgoing"):
            item = self.outgoing.pop(e.get("id"), None)
            if item:
                self.transfers.remove(item)
            self.transfer.set_visible(bool(self.outgoing))
            self.changed(self.text.get_buffer())
        elif self.session and kind in ("started", "hashing", "progress") and e.get("outgoing"):
            ident = e["id"]
            if ident not in self.outgoing:
                item = self.partial_row(e, True)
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
                    self.toast(tr("New transfer request"))
                elif e["id"] in self.progress:
                    self.update_transfer(self.progress[e["id"]], e)
                    return
            else:
                self.pending.pop(e["id"], None)
                if kind == "failed":
                    self.toast(tr("Could not finish receiving"))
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
        sys.exit(tr("Choose local files instead of URIs"))
    sys.exit(TailShare(HERE / "tailshare").run(sys.argv))
