"""Run under xvfb-run, with no network or access to the user's clipboard."""
import base64
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

from tailshare_i18n import LANGUAGE
from tailshare import Adw, Bridge, Gdk, Gio, GLib, Gtk, Window, file_hint, link_scheme, title_of, progress_text

FP = "01" * 32
PIXEL = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
READY = dict(type="ready", ip="", fp="00" * 32, self="nLab", qr=PIXEL)
PEERS = dict(type="peers", peers=[dict(id="nOne", name="Компьютер", trusted=True, fp=FP, online=True),
                                 dict(id="nTwo", name="Телефон", trusted=False, fp="", online=True)])


def expected(en, ru):
    return ru if LANGUAGE == "ru" else en


def spin(seconds=.1):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        GLib.MainContext.default().iteration(False)
        time.sleep(.002)


class AppTest(unittest.TestCase):
    def test_preparing_hash(self):
        self.w.event(dict(type="hashing", outgoing=True, id="out", name="file", total=1024, done=0))
        row = self.w.outgoing["out"]
        self.assertIn("SHA-256", row.detail.get_label())
        self.assertFalse(row.transferring)
        self.w.event(dict(type="progress", outgoing=True, id="out", name="file", total=1024, done=512))
        self.assertTrue(row.transferring)
        self.assertNotIn("SHA-256", row.detail.get_label())

    @classmethod
    def setUpClass(cls):
        Adw.init()
        cls.app = Adw.Application(application_id="io.github.bropines.TailShare.Test")
        cls.app.register(None)

    def setUp(self):
        with patch("tailshare.Bridge") as fake:
            self.pipe = fake.return_value
            self.w = Window(self.app, Path("/unused/mock"))
        self.w.present()
        self.w.event(READY)
        self.w.event(PEERS)
        spin()

    def tearDown(self):
        self.w.close()
        self.pipe.close.assert_called_once()

    def open_tool(self):
        tool = dict(id="sync-exchange", group="Sync", groupRu="Синхронизация",
                    title="Exchange", ru="Обмен", help="Help", helpRu="Справка",
                    confirm=True, exclusive=True, fields=[
                        dict(key="peer", type="peer", label="Recipient"),
                        dict(key="folder", type="folder", label="Folder"),
                        dict(key="n", type="number", label="Number", default="12"),
                        dict(key="check", type="bool", label="Check", default="true"),
                        dict(key="ip", type="ip", label="Address", optional=True),
                        dict(key="name", type="text", label="Name", optional=True)])
        self.w.event(dict(READY, tools=[tool, dict(id="other", title="Other", group="Sync", groupRu="Синхронизация")]))
        self.w.event(dict(PEERS, peers=[dict(PEERS["peers"][0], online=False), PEERS["peers"][1]]))
        self.w.open_tools.emit("activated")
        self.pipe.post.reset_mock()
        return self.w.tools

    def test_tools_review(self):
        t = self.open_tool()
        self.assertEqual(t.help.get_label(), expected("Help", "Справка"))
        self.assertEqual(t.devices, [("nOne", FP)])
        self.assertTrue(t.warning.get_visible())
        t.peer.set_selected(1)
        t.inputs[1][1].set_text("/tmp/test")
        with patch.object(self.w, "confirm") as ask:
            self.w.pending["request"] = {}
            t.submit()
            self.w.pending.clear()
            for ip in ("127.0.0.1", "8.8.8.8"):
                t.inputs[4][1].set_text(ip)
                t.submit()
            t.inputs[4][1].set_text("10.0.0.1")
            t.inputs[2][1].set_text("1.2")
            t.submit()
            ask.assert_not_called()
            t.inputs[2][1].set_text("12")
            t.submit()
            self.pipe.post.assert_not_called()
            self.assertIn("/tmp/test", ask.call_args.kwargs["preview"])
            self.w.event(dict(PEERS, peers=[dict(PEERS["peers"][0], fp="ab"*32)]))
            ask.call_args.args[3]()
            self.pipe.post.assert_not_called()
            self.assertEqual(t.peer.get_selected(), 0)
            t.peer.set_selected(1)
            t.submit()
            ask.call_args.args[3]()
            self.pipe.post.assert_called_once_with("tool", lang=LANGUAGE, value="sync-exchange", fp="ab"*32, accepted=True,
                options=dict(peer="nOne", folder="/tmp/test", n="12", check="true", ip="10.0.0.1", name=""))
        self.w.event(dict(type="tool", id=t.running, action="error", value="<error>"))
        self.assertFalse(t.running)
        t.dialog.force_close()

    def test_relay_receive_review_and_language(self):
        fields = [dict(key=k, type=t, label=k, ru=k, default="1024" if k == "limit" else "")
                  for k, t in (("url", "text"), ("token", "file"), ("identity", "file"), ("id", "text"),
                               ("sha256", "text"), ("folder", "folder"), ("name", "text"), ("limit", "number"))]
        tool = dict(id="relay-receive", group="Offline relay", groupRu="Ретранслятор",
                    title="Receive encrypted file", ru="Получить с сервера", confirm=True, fields=fields)
        self.w.event(dict(READY, tools=[tool]))
        self.w.open_tools.emit("activated")
        t = self.w.tools
        spin()
        self.assertEqual(len(t.inputs), 8)
        options = dict(url="https://relay.example", token="/tmp/token", identity="/tmp/recipient.key",
                       id="ef"*16, sha256="ab"*32, folder="/tmp/inbox", name="файл.txt", limit="1024")
        for field, widget in t.inputs:
            if field["key"] != "limit":
                widget.set_text(options[field["key"]])
        for i, bad in [(0,"https://relay.example/private"), (0,"https://user@relay.example"),
                       (3,"bad-id"), (4,"f"*63), (6,"../name")]:
            field, widget = t.inputs[i]
            widget.set_text(bad)
            self.assertIsNone(t.request())
            widget.set_text(options[field["key"]])
        self.pipe.post.reset_mock()
        with patch.object(self.w, "confirm") as ask:
            t.run.emit("clicked")
            self.pipe.post.assert_not_called()
            for value in options.values():
                self.assertIn(value, ask.call_args.kwargs["preview"])
            ask.call_args.args[3]()
            self.pipe.post.assert_called_once_with("tool", lang=LANGUAGE, value="relay-receive",
                                                   fp="", accepted=True, options=options)
        self.w.event(dict(type="tool", id=t.running, action="done"))
        t.dialog.force_close()

    def test_tools_confirmation_can_cancel(self):
        t = self.open_tool()
        t.peer.set_selected(1)
        t.inputs[1][1].set_text("/tmp/файл")
        t.run.emit("clicked")
        spin()
        review = self.w.get_visible_dialog()
        self.assertIsInstance(review, Adw.AlertDialog)
        self.assertEqual(review.get_default_response(), "no")
        review.close()
        spin()
        self.pipe.post.assert_not_called()
        t.dialog.force_close()

    def test_tools_output(self):
        t = self.open_tool()
        t.selector.set_selected(1)
        self.pipe.post.assert_not_called()
        t.run.emit("clicked")
        self.pipe.post.assert_called_once_with("tool", lang=LANGUAGE, value="other", fp="", accepted=True, options={})
        self.assertFalse(t.dialog.get_can_close())
        self.w.event(dict(type="tool", action="started", id="other"))
        self.w.event(dict(type="tool", action="output", id="other", value="х"*80000))
        buf = t.output.get_buffer()
        self.assertEqual(buf.get_char_count(), t.OUTPUT_LIMIT)
        t.stop.emit("clicked")
        self.pipe.post.assert_called_with("tool-cancel")
        self.w.event(dict(type="tool", action="done", id="other"))
        self.assertTrue(t.dialog.get_can_close())
        self.w.event(READY)
        self.assertIsNone(self.w.tools)
        self.assertFalse(buf.get_char_count())

    def test_tools_incoming_requests(self):
        def buttons(widget):
            if isinstance(widget, Gtk.Button):
                yield widget
            child = widget.get_first_child()
            while child is not None:
                yield from buttons(child)
                child = child.get_next_sibling()

        guest = dict(id="guest", title="Guest", group="Nearby", fields=[])
        self.w.event(dict(READY, tools=[guest]))
        self.w.open_tools.emit("activated")
        t = self.w.tools
        t.run.emit("clicked")
        self.w.event(dict(type="tool", id="guest", action="output", qr=PIXEL, value="https://guest/#secret"))
        self.pipe.post.reset_mock()
        for cmd, kind in (("accept", "file"), ("reject", "link")):
            self.w.event(dict(type="offer", id=kind, kind=kind, peer="nOne", total=10))
            spin()
            self.assertTrue(t.requests.get_mapped())
            self.pipe.post.assert_not_called()
            control = next(b for b in buttons(t.requests)
                           if (b.has_css_class("suggested-action") if cmd == "accept"
                               else b.get_icon_name() == "window-close-symbolic"))
            self.assertTrue(control.is_sensitive())
            control.emit("clicked")
            self.pipe.post.assert_called_once_with(cmd, id=kind)
            self.pipe.post.reset_mock()
            self.w.event(dict(type="cancelled", id=kind))
            self.assertFalse(t.requests.get_visible())
            self.assertEqual(t.running, "guest")
            self.assertIsNotNone(t.guest_qr.get_paintable())
        self.w.event(dict(type="tool", id="guest", action="done"))
        t.dialog.force_close()

    def test_guest_credentials_expire(self):
        guest = dict(id="guest", title="Guest", group="Nearby", fields=[])
        self.w.event(dict(READY, tools=[guest]))
        self.w.open_tools.emit("activated")
        t = self.w.tools
        buf = t.output.get_buffer()
        for ending in ("done", "error", "cancel", "switch"):
            t.run.emit("clicked")
            self.w.event(dict(type="tool", id="guest", action="output", qr=PIXEL, value=""))
            self.assertTrue(t.guest_qr.get_visible())
            self.assertIsNotNone(t.guest_qr.get_paintable())
            self.w.event(dict(type="tool", id="guest", action="output", value="https://guest/#secret"))
            self.assertGreater(buf.get_char_count(), 0)
            if ending == "cancel":
                t.stop.emit("clicked")
                self.w.event(dict(type="tool", id="guest", action="output", qr=PIXEL, value="late"))
                self.assertFalse(buf.get_char_count())
                ending = "done"
            if ending == "switch":
                self.w.event(READY)
            else:
                self.w.event(dict(type="tool", id="guest", action=ending, value="https://guest/#secret"))
            self.assertFalse(t.guest_qr.get_visible())
            self.assertIsNone(t.guest_qr.get_paintable())
            self.assertFalse(buf.get_char_count())

    def test_transport(self):
        w = self.w
        w.quic.set_active(True)
        w.prehash.set_active(True)
        self.assertTrue(w.apply.get_sensitive())
        with patch.object(w, "confirm", side_effect=lambda title, details, yes, fn: fn()):
            w.apply_limits()
        self.assertTrue(self.pipe.post.call_args.kwargs["quic"])
        self.assertTrue(self.pipe.post.call_args.kwargs["prehash"])
        w.event(dict(READY, quic=True, prehash=True, ip="auto:192.168.0.1"))
        self.assertTrue(w.quic.get_sensitive())
        self.assertFalse(w.apply.get_sensitive())
        w.event(dict(READY, quicAvailable=False))
        self.assertFalse(w.quic.get_sensitive())
        w.event(dict(READY, ip="192.168.0.1"))
        self.assertFalse(w.quic.get_sensitive())
        self.assertFalse(w.quic.get_active())

    def enable_drive(self):
        drive = self.w.drive
        with patch("tailshare.save_drive") as save:
            drive.toggle.set_active(True)
            save.assert_called_once_with(True)
        self.w.stack.set_visible_child_name("drive")
        return drive

    def test_drive_share_requires_consent_and_matching_pin(self):
        d = self.w.drive
        self.assertFalse(d.page.get_visible())
        self.assertFalse(d.ram.get_visible())
        self.pipe.post.reset_mock()
        d.request("list", id="nOne", fp=FP)
        self.enable_drive()
        self.assertTrue(d.page.get_visible())
        with patch.object(self.w, "choose", side_effect=lambda mode, fn: fn(["/tmp/folder"])), \
                patch.object(self.w, "confirm") as ask:
            d.share.emit("clicked")
            self.pipe.post.assert_not_called()
            self.assertIn("/tmp/folder", ask.call_args.kwargs["preview"])
            ask.call_args.args[3]()
            self.pipe.post.assert_called_once_with("drive-share", id="nOne", fp=FP, value="/tmp/folder")
            self.w.event(dict(type="drive", action="share", peer="nOne"))
            self.assertTrue(d.sharing.get_visible())
            self.assertFalse(d.toggle.get_sensitive())
            d.browse.emit("clicked")
            d.request("stop")
            self.pipe.post.assert_called_with("drive-stop")
            self.w.event(dict(type="drive", action="stop"))
            self.assertFalse(d.sharing.get_visible())
            self.assertTrue(d.cancel.get_visible())
            d.cancel.emit("clicked")
            self.pipe.post.assert_called_with("drive-cancel")
            self.w.event(dict(type="drive", action="cancel"))
            self.assertTrue(d.toggle.get_sensitive())
            self.w.set_peers([dict(PEERS["peers"][0], fp="2"*64)])
            self.pipe.post.reset_mock()
            ask.call_args.args[3]()
            self.pipe.post.assert_not_called()

    def test_drive_thumbnail_and_single_removal(self):
        d = self.enable_drive()
        item = dict(name="image.png", id="snap", size=128)
        d.request("pins")
        self.pipe.post.reset_mock()
        self.w.event(dict(type="drive", action="pins", items=[item]))
        self.pipe.post.assert_not_called()
        d.request("thumbnail", value=item["id"])
        self.pipe.post.assert_called_once_with("drive-thumbnail", value="snap")
        with patch("tailshare.Adw.AlertDialog") as dialog:
            self.w.event(dict(type="drive", action="thumbnail", value=PIXEL))
            dialog.return_value.present.assert_called_once_with(self.w)
            dialog.reset_mock()
            d.show_thumbnail("not png")
            dialog.assert_not_called()
        with patch.object(self.w, "confirm") as ask:
            self.pipe.post.reset_mock()
            d.remove_pin(item)
            self.pipe.post.assert_not_called()
            ask.call_args.args[3]()
            self.pipe.post.assert_called_once_with("drive-remove", value="snap")
            self.w.event(dict(type="drive", action="remove"))
            self.assertFalse(d.results.get_visible())

    def test_drive_webdav_secret_is_opt_in(self):
        d = self.enable_drive()
        self.pipe.post.reset_mock()
        with patch.object(self.w, "confirm") as ask, patch.object(self.w, "copy") as copy:
            d.mount.emit("clicked")
            self.pipe.post.assert_not_called()
            ask.call_args.args[3]()
            self.pipe.post.assert_called_once_with("drive-mount", id="nOne", fp=FP)
            self.w.event(dict(type="drive", action="mount", peer="nOne", value="http://127.0.0.1:4433/secret/"))
            self.assertFalse(d.toggle.get_sensitive())
            self.assertEqual(d.address.get_text(), "")
            d.reveal.set_active(True)
            self.assertEqual(d.address.get_text(), "dav://127.0.0.1:4433/secret/")
            d.request("unmount")
            self.pipe.post.assert_called_with("drive-unmount")
            self.w.event(dict(type="drive", action="unmount"))
            self.assertEqual(d.address.get_text(), "")
            self.assertFalse(d.reveal.get_visible())
            copy.assert_not_called()
            d.request("mount", **d.peer())
            self.w.event(dict(type="drive", action="mount", peer="nOne", value="http://127.0.0.1:80@other/key/"))
            self.pipe.post.assert_called_with("drive-unmount")
            self.assertEqual(d.url, "")

    def test_drive_session_revocation(self):
        d = self.enable_drive()
        d.request("mount", **d.peer())
        self.w.event(dict(type="drive", action="mount", peer="nOne", value="http://127.0.0.1:4433/secret/"))
        d.reveal.set_active(True)
        self.w.set_peers([dict(PEERS["peers"][0], fp="2"*64)])
        self.pipe.post.assert_called_with("drive-unmount")
        self.assertEqual(d.address.get_text(), "")
        self.w.event(dict(type="drive", action="unmount"))
        d.request("share", **d.peer(), value="/tmp/folder")
        self.w.set_peers([])
        self.w.event(dict(type="drive", action="share", peer="nOne"))
        self.pipe.post.assert_called_with("drive-stop")
        self.assertFalse(d.sharing.get_visible())

    def test_malformed_events(self):
        for event in ([], {}, {"type":"ready"}, {"type":"pair"}, {"type":"interfaces"},
                      {"type":"drive"}, {"type":"peers","peers":[{}]}, {"type":"progress"}):
            self.w.event(event)

    def test_drive_preview_and_cancel_preparation(self):
        d = self.enable_drive()
        d.request("share", **d.peer(), value="/tmp/folder")
        d.cancel.emit("clicked")
        self.pipe.post.assert_called_with("drive-stop")
        self.w.event(dict(type="drive", action="cancel"))
        self.assertTrue(d.toggle.get_sensitive())
        d.request("preview", **d.peer(), value="item")
        self.pipe.post.assert_called_with("drive-preview", id="nOne", fp=FP, value="item")
        with patch("tailshare.Adw.AlertDialog") as dialog:
            self.w.event(dict(type="drive", action="preview", peer="nOne", value="<b>plain text</b>"))
            dialog.return_value.present.assert_called_once_with(self.w)

    def test_drive_remote_search_paging_and_stale_results(self):
        d = self.enable_drive()
        self.w.set_default_size(360, 600)
        d.browse.emit("clicked")
        self.pipe.post.assert_called_with("drive-list", id="nOne", fp=FP)
        items = [dict(name="dir/файл" + str(i), id=str(i), size=i) for i in range(44)]
        self.w.event(dict(type="drive", action="list", peer="nOne", items=items))
        self.assertTrue(d.next.get_sensitive())
        d.next.emit("clicked")
        self.assertTrue(d.previous.get_sensitive())
        d.search.set_text("ФАЙЛ38")
        d.search.emit("search-changed")
        spin(.3)
        self.assertLessEqual(self.w.get_width(), 380)
        self.assertEqual(d.listbox.get_first_child().get_title(), "dir/файл38")
        self.assertIsNone(d.listbox.get_first_child().get_next_sibling())
        self.w.event(PEERS)
        self.assertTrue(d.results.get_visible())
        self.w.set_peers([dict(PEERS["peers"][0], fp="2"*64)])
        self.assertFalse(d.results.get_visible())
        d.browse.emit("clicked")
        self.w.event(PEERS)
        self.w.event(dict(type="drive", action="list", peer="nOne", items=items))
        self.assertFalse(d.results.get_visible())

    def test_drive_offline_save_clear_and_settings(self):
        d = self.enable_drive()
        d.ram.set_value(512)
        d.disk.set_value(65536)
        d.prefetch.set_active(True)
        self.assertTrue(self.w.apply.get_sensitive())
        with patch.object(self.w, "confirm", side_effect=lambda title, details, yes, fn: fn()):
            self.w.apply_limits()
            self.pipe.post.assert_called_with("settings", quota=8 << 30, rate=0, streams=0,
                                              eco=False, compression=False, quic=False, prehash=False, ram=512, disk=65536, prefetch=True)
            self.w.event(dict(READY, ram=512, disk=65536, prefetch=True))
            self.assertFalse(self.w.apply.get_sensitive())
            d.pins.emit("clicked")
            self.pipe.post.assert_called_with("drive-pins")
            self.w.event(dict(type="drive", action="pins", items=[dict(id="snapshot", name="name")]))
            with tempfile.TemporaryDirectory() as root:
                output = str(Path(root) / "new")
                with patch.object(self.w, "choose", side_effect=lambda mode, fn: fn([output])):
                    d.save(dict(value="snapshot"))
                    self.pipe.post.assert_called_with("drive-get", value="snapshot", paths=[output])
                    self.w.event(dict(type="drive", action="get"))
                    Path(output).touch()
                    self.pipe.post.reset_mock()
                    d.save(dict(value="snapshot"))
                    self.pipe.post.assert_not_called()
            d.clear()
            self.pipe.post.assert_called_with("drive-clear")
            self.w.event(dict(type="drive", action="clear"))
            self.assertFalse(d.results.get_visible())

    def test_partial_manager(self):
        w = self.w
        w.event(dict(type="partials", items=[dict(id="p", name="a.bin", done=1 << 32, total=1 << 33)]))
        self.assertIsNotNone(w.partial_box.get_first_child())
        self.assertFalse(w.empty.get_visible())
        w.event(dict(type="resumable", items=[dict(id="out-1", name="dir", peer="nOne")]))
        self.assertIsNotNone(w.resume_box.get_first_child())
        w.event(dict(type="partials", items=[]))
        self.assertTrue(w.empty.get_visible())
        w.event(dict(type="disconnected"))
        self.assertIsNone(w.resume_box.get_first_child())

    def test_mcp_reconnect_invalidates_confirmation(self):
        w = self.w
        w.event(dict(READY, mcpSession="x"*32))
        self.assertFalse(w.mcp.get_sensitive())
        w.event(dict(READY, mcpSession="a"*32))
        self.pipe.post.reset_mock()
        w.mcp_action.emit("clicked")
        prompt = w.get_visible_dialog()
        w.event(dict(READY, mcpSession="b"*32))
        prompt.emit("response", "yes")
        prompt.force_close()
        spin()
        self.pipe.post.assert_not_called()

    def test_mcp(self):
        w = self.w
        self.assertFalse(w.mcp_enabled)
        self.assertFalse(w.mcp_copy.get_visible())
        self.pipe.post.assert_called_once_with("connect", ip="")
        self.assertFalse(w.mcp.get_sensitive())
        w.event(dict(READY, mcpSession="a"*32))
        self.assertTrue(w.mcp.get_sensitive())
        self.pipe.post.reset_mock()
        w.mcp_action.emit("clicked")
        prompt = w.get_visible_dialog()
        self.assertEqual(prompt.get_default_response(), "no")
        prompt.emit("response", "no")
        prompt.force_close()
        spin()
        self.pipe.post.assert_not_called()
        w.mcp_action.emit("clicked")
        prompt = w.get_visible_dialog()
        prompt.emit("response", "yes")
        prompt.force_close()
        spin()
        self.pipe.post.assert_called_once_with("mcp-enable", accepted=True, value="a"*32, options={})
        self.assertFalse(w.mcp_enabled)
        w.event(dict(type="mcp", enabled=True, config="private"))
        self.assertTrue(w.mcp_copy.get_visible())
        with patch.object(w, "copy") as copied:
            w.mcp_copy.emit("clicked")
            copied.assert_called_once_with("private")
        w.event(READY)
        self.pipe.post.assert_called_with("mcp-status")
        self.assertTrue(w.mcp_enabled)
        w.mcp_action.emit("clicked")
        self.pipe.post.assert_called_with("mcp-disable")
        w.event(dict(type="mcp", enabled=False, config="stale"))
        self.assertEqual(w.mcp_config, "")
        w.event(dict(type="mcp", enabled=True, error="error", config="stale"))
        self.assertTrue(w.mcp_enabled)
        self.assertFalse(w.mcp_copy.get_visible())
        w.event(dict(type="disconnected"))
        w.event(dict(type="mcp", enabled=True, config="late"))
        self.assertFalse(w.mcp_enabled)
        self.assertFalse(w.mcp.get_sensitive())
        self.assertEqual(w.mcp_config, "")

    def start_mcp(self, **grants):
        self.w.event(dict(READY, mcpSession="a"*32))
        self.w.event(dict(type="mcp", enabled=True, options=grants, config="private"))
        self.pipe.post.reset_mock()
        return dict(type="mcp-confirm", id="c"*32, action="text", peer="nOne", fp=FP, value="hello")

    def test_mcp_grants(self):
        w = self.w
        w.event(dict(READY, mcpSession="a"*32))
        self.pipe.post.reset_mock()
        w.mcp_action.emit("clicked")
        prompt = w.get_visible_dialog()
        checks = list(prompt.get_extra_child())
        self.assertEqual(len(checks), 3)
        self.assertFalse(any(c.get_active() for c in checks))
        checks[0].set_active(True)
        checks[2].set_active(True)
        prompt.emit("response", "yes")
        prompt.force_close()
        spin()
        grants = {"send": "1", "manage": "1"}
        self.pipe.post.assert_called_once_with("mcp-enable", accepted=True, value="a"*32, options=grants)
        event = self.start_mcp(**grants)
        for check in checks:
            self.assertEqual(check.get_child().get_label() in w.mcp.get_subtitle(), check.get_active())
        for fields in [dict(action="reject"), dict(action="other"), dict(action=["send"]),
                       dict(action="file", value="/tmp/not-picked"), dict(fp=""), dict(peer="")]:
            w.event(dict(event, **fields))
            self.pipe.post.assert_called_once_with("mcp-decision", id=event["id"], accepted=False)
            self.pipe.post.reset_mock()
            self.assertIsNone(w.mcp_pending)
        w.event(dict(type="mcp", enabled=True, options={"send": True}))
        w.event(event)
        self.pipe.post.assert_called_once_with("mcp-decision", id=event["id"], accepted=False)

    def test_mcp_approvals(self):
        w = self.w
        event = self.start_mcp(send="1", receive="1", manage="1")
        body = "<b>send</b>\n" + "a"*3000 + "\u202e!"
        for i, action in enumerate(("text", "link", "accept", "reject", "pause", "resume", "cancel")):
            key = f"{i:032x}"
            w.event(dict(event, id=key, action=action, value=body))
            prompt = w.get_visible_dialog()
            self.assertEqual(prompt.get_default_response(), "no")
            self.assertEqual(prompt.get_close_response(), "no")
            self.assertIn("nOne", prompt.get_body())
            self.assertIn(FP, prompt.get_body().replace(" ", ""))
            preview = prompt.get_extra_child().get_child().get_child().get_text()
            self.assertEqual(preview, body.replace("\u202e", r"\u{202e}"))
            self.pipe.post.assert_not_called()
            w.event(dict(type="mcp-expired", id="d"*32))
            prompt.emit("response", "yes")
            prompt.emit("response", "yes")
            prompt.force_close()
            spin()
            self.pipe.post.assert_called_once_with("mcp-decision", id=key, accepted=True)
            self.pipe.post.reset_mock()
        w.event(event)
        w.get_visible_dialog().close()
        spin()
        self.pipe.post.assert_called_once_with("mcp-decision", id=event["id"], accepted=False)

    def test_mcp_busy_expiry_and_reconnect(self):
        w = self.w
        event = self.start_mcp(send="1")
        w.confirm("busy", "unrelated", "yes", lambda: None)
        first = w.get_visible_dialog()
        w.event(event)
        self.assertIs(w.get_visible_dialog(), first)
        self.pipe.post.assert_called_once_with("mcp-decision", id=event["id"], accepted=False)
        first.force_close()
        spin()
        self.pipe.post.reset_mock()
        w.event(event)
        prompt = w.get_visible_dialog()
        w.event(dict(type="mcp-expired", id=event["id"]))
        prompt.emit("response", "yes")
        spin()
        self.pipe.post.assert_not_called()
        self.assertIsNone(w.mcp_pending)
        w.event(dict(event, id="f"*32))
        prompt = w.get_visible_dialog()
        w.event(dict(READY, mcpSession="b"*32))
        prompt.emit("response", "yes")
        spin()
        self.pipe.post.assert_called_once_with("mcp-status")
        self.assertIsNone(w.mcp_pending)

    def test_mcp_picker(self):
        w = self.w
        event = dict(self.start_mcp(send="1"), action="file", value="")
        with patch("tailshare.Gtk.FileDialog") as chooser, tempfile.TemporaryDirectory() as root:
            file = Path(root) / "sample.txt"
            file.write_text("test")
            picker = chooser.return_value
            for i, mode in enumerate(("file", "folder", "remote", "cancel", "expire", "disable")):
                key = f"{i:032x}"
                w.event(dict(event, id=key))
                prompt = w.get_visible_dialog()
                prompt.emit("response", "yes")
                prompt.force_close()
                spin()
                self.pipe.post.assert_not_called()
                _, cancellable, finish = picker.open.call_args.args
                picker.open_finish.return_value = Gio.File.new_for_path(str(file))
                if mode == "disable":
                    w.event(dict(type="mcp", enabled=False))
                elif mode == "expire":
                    w.event(dict(type="mcp-expired", id=key))
                elif mode == "folder":
                    picker.open_finish.return_value = Gio.File.new_for_path(root)
                elif mode == "remote":
                    picker.open_finish.return_value = Gio.File.new_for_uri("sftp://example.org/file")
                elif mode == "cancel":
                    picker.open_finish.side_effect = GLib.Error("dismissed")
                finish(picker, None)
                picker.open_finish.side_effect = None
                if mode == "file":
                    self.pipe.post.assert_called_once_with("mcp-decision", id=key, accepted=True, value=str(file))
                elif mode in ("expire", "disable"):
                    self.assertTrue(cancellable.is_cancelled())
                    self.pipe.post.assert_not_called()
                else:
                    self.pipe.post.assert_called_once_with("mcp-decision", id=key, accepted=False)
                self.assertIsNone(w.mcp_pending)
                self.pipe.post.reset_mock()

    def test_send(self):
        self.assertFalse(self.w.send.get_sensitive())
        self.w.text.get_buffer().set_text("текст\nс продолжением")
        self.w.send.emit("clicked")
        self.pipe.post.assert_called_with("text", id="nOne", fp=FP, value="текст\nс продолжением")
        self.w.event(dict(type="status", message="Отправка…"))
        self.assertTrue(self.w.transfer.get_visible())
        self.w.event(dict(type="status", message="Доставлено"))
        self.w.target.set_selected(1)
        self.assertFalse(self.w.compose.get_sensitive())
        self.w.send_text()
        self.assertEqual(self.pipe.post.call_count, 2)

    def test_guidance_and_pairing_controls(self):
        w = self.w
        self.assertTrue(w.target_icon.has_css_class("accent"))
        self.assertFalse(w.guide.get_visible())
        w.target.set_selected(1)
        self.assertTrue(w.guide.get_visible())
        self.assertFalse(w.compose.get_visible())
        self.assertFalse(w.review_button.get_sensitive())
        self.assertFalse(w.target_icon.has_css_class("accent"))
        w.guide_action.emit("clicked")
        self.assertEqual(w.stack.get_visible_child_name(), "pair")
        self.assertEqual(w.peer_id.get_text(), "nTwo")
        self.assertFalse(w.trust.get_sensitive())
        w.pin.set_text(FP)
        self.assertTrue(w.trust.get_sensitive())
        w.peer_id.set_text("nOne")
        self.assertTrue(w.unpin.get_visible())
        self.assertFalse(w.trust.get_sensitive())
        w.peer_id.set_text("nTwo")
        self.assertFalse(w.unpin.get_visible())
        w.event(dict(type="disconnected"))
        w.guide_action.emit("clicked")
        self.assertEqual(w.stack.get_visible_child_name(), "network")
        self.pipe.post.assert_called_once_with("connect", ip="")

    def test_draft_feedback(self):
        w = self.w
        buf = w.text.get_buffer()
        self.assertTrue(w.placeholder.get_visible())
        w.link.set_active(True)
        buf.set_text("file:///bad")
        self.assertFalse(w.placeholder.get_visible())
        self.assertTrue(w.draft_error.get_visible())
        self.assertFalse(w.add_files.get_sensitive())
        self.assertFalse(w.send.get_sensitive())
        buf.set_text("https://example.org")
        self.assertTrue(w.send.get_sensitive())
        self.assertTrue(w.add_files.get_sensitive())
        self.assertFalse(w.draft_error.get_visible())
        w.link.set_active(False)
        buf.set_text("я" * 32769)
        self.assertFalse(w.send.get_sensitive())
        buf.set_text("я" * 32768)
        self.assertTrue(w.send.get_sensitive())
        buf.set_text("")
        self.assertFalse(w.add_files.get_sensitive())
        self.assertTrue(w.placeholder.get_visible())
        self.pipe.post.assert_called_once_with("connect", ip="")

    def test_network_active_and_dirty_states(self):
        w = self.w
        self.assertFalse(w.connect_tail.get_visible())
        self.assertTrue(w.tail_active.get_visible())
        self.assertFalse(w.apply.get_sensitive())
        w.rate.set_value(30)
        self.assertFalse(w.apply.get_sensitive())
        w.rate.set_value(64)
        self.assertTrue(w.apply.get_sensitive())
        w.rate.set_value(0)
        self.assertFalse(w.apply.get_sensitive())
        ip = "192.168.11.2"
        w.event(dict(type="interfaces", ips=[ip]))
        _, action, mark = w.lan_actions[0]
        self.assertTrue(action.get_visible())
        w.event(dict(READY, ip=ip))
        self.assertTrue(w.connect_tail.get_visible())
        self.assertFalse(action.get_visible())
        self.assertTrue(mark.get_visible())
        w.event(dict(type="disconnected"))
        self.assertTrue(action.get_visible())
        self.assertFalse(mark.get_visible())
        self.assertFalse(w.network_button.has_css_class("accent"))

    def test_language_controls_and_feedback(self):
        w = self.w
        self.assertEqual(w.send.get_label(), expected("Send", "Отправить"))
        self.assertEqual(w.inbox_page.get_title(), expected("Inbox", "Входящие"))
        self.assertEqual(w.language.get_title(), expected("Language", "Язык"))
        self.assertEqual(w.language.get_model().get_string(0), expected("System", "Как в системе"))
        with patch.object(w, "toast") as toast:
            w.event(dict(type="status", message="Доставлено", messageEn="Delivered"))
            toast.assert_called_with(expected("Delivered", "Доставлено"))
            w.event(dict(type="error", message="untrusted peer"))
            toast.assert_called_with(expected("untrusted peer", "Устройство не является доверенным"))
        w.text.get_buffer().set_text("untouched")
        chosen = w.language.get_selected()
        with patch("tailshare.save_choice", side_effect=OSError("read-only")):
            w.language.set_selected((chosen + 1) % 3)
        self.assertEqual(w.language.get_selected(), chosen)
        with patch("tailshare.save_choice") as save:
            w.language.set_selected(2 if chosen != 2 else 1)
            save.assert_called_once_with("ru" if chosen != 2 else "en")
        self.assertEqual(w.text.get_buffer().get_char_count(), len("untouched"))
        self.pipe.post.assert_called_once_with("connect", ip="")

    def test_selection_change(self):
        for changed in ("nTwo", "nOne"):
            self.w.event(READY)
            self.w.event(PEERS)
            self.w.text.get_buffer().set_text("do not redirect")
            revised = dict(type="peers", peers=[dict(id=changed, trusted=True, fp="ed" * 32,
                                                      name="Компьютер", online=True)])
            for _ in range(2):
                self.w.event(revised)
                self.assertEqual(self.w.current(), {})
                self.assertFalse(self.w.recipient())
                self.assertFalse(self.w.text.get_buffer().get_char_count())
                self.w.send_text()
                self.pipe.post.assert_called_once_with("connect", ip="")
            self.w.target.set_selected(1)
            self.assertEqual(self.w.recipient()["id"], changed)

    def test_failed_and_decode(self):
        self.w.event(dict(type="offer", id="one", peer="nOne", kind="file", total=2))
        self.w.event(dict(type="failed", id="one"))
        self.assertFalse(self.w.pending)
        with patch.object(self.w, "choose", side_effect=lambda mode, fn: fn(["/tmp/test.png"])):
            self.w.scan()
        self.pipe.post.assert_called_with("decode-image", value="/tmp/test.png")
        self.w.pin.set_text("tailshare://pair?v=1")
        self.w.review()
        self.pipe.post.assert_called_with("decode", value="tailshare://pair?v=1")

    def test_views_and_state(self):
        self.w.set_default_size(360, 600)
        for tab in ("send", "pair", "inbox", "network"):
            self.w.stack.set_visible_child_name(tab)
            spin(.15)
        self.assertLessEqual(self.w.get_width(), 380)
        self.w.event(dict(type="interfaces", ips=["192.168.10.2"]))
        self.assertEqual(len(self.w.addresses), 1)
        self.w.event(dict(type="interfaces", ips=[]))
        self.assertEqual(len(self.w.addresses), 0)
        e = dict(id="one", name="Папка.zip", peer="nOne", kind="file", total=500)
        self.w.event(dict(type="offer", **e))
        self.assertEqual(self.w.inbox_page.get_badge_number(), 1)
        self.assertTrue(self.w.inbox_page.get_needs_attention())
        self.w.event(dict(type="progress", done=15, **e))
        self.assertFalse(self.w.inbox_page.get_needs_attention())
        self.w.event(dict(type="progress", done=25, **e))
        self.w.event(dict(type="received", **e))
        self.assertFalse(self.w.pending)
        self.assertEqual(len(self.w.history), 1)
        self.w.event(dict(type="disconnected"))
        self.assertFalse(self.w.history)
        self.assertFalse(self.w.recipient())
        self.assertFalse(self.w.self_row.get_subtitle())

    def test_pair_requires_confirmation(self):
        self.w.event(dict(type="pair", id="nTwo", fp=FP))
        spin()
        self.pipe.post.assert_called_once_with("connect", ip="")
        self.w.get_visible_dialog().close()
        spin()
        self.pipe.post.assert_called_once_with("connect", ip="")

    def test_p4_link_open_is_explicit(self):
        for value in ("https://host/<bad>", "file:///etc/passwd", "intent://settings", "steam:open", "tg://",
                      "https://u@host", "http://host/\\test", "https://host/\npath", "https://host/\u202e",
                      "mailto:joe", "tg://example:bad", "https://host/" + "x" * 16384):
            self.assertIsNone(link_scheme(value))
        for scheme in ("http", "https", "tg", "steam", "zoommtg", "spotify", "discord"):
            self.assertEqual(link_scheme(scheme + "://example/path"), scheme)
        value = "tg://resolve?domain=test"
        with patch("tailshare.Gio.AppInfo.get_all_for_type", return_value=[]), \
             patch("tailshare.Gio.AppInfo.launch_default_for_uri") as launch:
            self.w.event(dict(type="received", id="x", peer="nOne", kind="link", value=value, total=24))
            launch.assert_not_called()
            self.w.open_link(value)
            spin()
            launch.assert_not_called()
            self.w.get_visible_dialog().emit("response", "yes")
            self.w.get_visible_dialog().close()
            spin()
            launch.assert_called_once()
            self.assertEqual(launch.call_args.args[0], value)

    def test_p4_remembered_handler(self):
        value = "https://example.org/"
        app = Mock()
        app.get_id.return_value = "browser.desktop"
        app.get_display_name.return_value = "Browser"
        with patch("tailshare.Gio.AppInfo.get_all_for_type", return_value=[app]), \
             patch("tailshare.preference", return_value="browser.desktop"), \
             patch("tailshare.Gio.AppInfo.launch_default_for_uri") as fallback:
            self.w.open_link(value)
            spin()
            app.launch_uris.assert_not_called()
            self.w.get_visible_dialog().emit("response", "yes")
            self.w.get_visible_dialog().close()
            spin()
            app.launch_uris.assert_called_once()
            self.assertEqual(app.launch_uris.call_args.args[0], [value])
            fallback.assert_not_called()

    def test_p4_clipboard_image(self):
        texture = Gdk.Texture.new_from_bytes(GLib.Bytes.new(base64.b64decode(PIXEL)))
        self.w.review_image(self.w.recipient(), texture)
        spin()
        self.assertFalse(self.w.staged)
        self.w.get_visible_dialog().emit("response", "yes")
        self.w.get_visible_dialog().close()
        # PNG encoding runs on a worker. Wait for the GTK completion callback.
        deadline = time.monotonic() + 3
        while self.w.encoding_image and time.monotonic() < deadline:
            spin(.01)
        self.assertTrue(self.w.staged, "clipboard image was not staged")
        path = next(iter(self.w.staged))
        self.assertTrue(Path(path).read_bytes().startswith(b"\x89PNG"))
        self.pipe.post.assert_called_with("clipboard-image", value=path, id="nOne", fp=FP)
        self.w.event(dict(type="clipboard-imported", value="/unused"))
        self.assertTrue(Path(path).exists())
        self.w.event(dict(type="clipboard-imported", value=path))
        self.assertFalse(Path(path).exists())

    def test_p4_progress(self):
        e = dict(kind="batch", count=3, total=1 << 40, done=1 << 34, peer="nOne", speed=1000, eta=120)
        self.assertIn(expected("3 items", "3 шт."), title_of(e))
        self.assertIn("2:00", progress_text(e))
        for ident in ["a", "b"]:
            self.w.event(dict(type="started", outgoing=True, kind="batch", peer="nOne", id=ident))
            self.w.event(dict(type="progress", outgoing=True, id=ident, **e))
        self.assertEqual(set(self.w.outgoing), {"a", "b"})
        self.w.event(dict(type="finished", outgoing=True, id="a", message=""))
        self.assertEqual(set(self.w.outgoing), {"b"})
        self.w.event(dict(type="disconnected"))
        self.assertEqual(self.w.outgoing, {})

    def test_transfer_stages_and_cancel(self):
        w = self.w
        w.set_default_size(360, 600)
        meta = dict(id="case", peer="nOne", kind="file", name="архив" * 36 + ".zip")
        w.event(dict(meta, type="started", outgoing=True))
        sent = w.outgoing["case"]
        self.assertIn(expected("Preparing", "Подготовка"), sent.detail.get_text())
        self.assertTrue(sent.spinner.get_spinning())
        self.assertIsNone(w.progress_timer)
        event = dict(meta, type="progress", done=999, total=1000, speed=16000, eta=3785)
        w.event(dict(event, outgoing=True))
        w.event(event)
        incoming = w.progress["case"]
        for item in (sent, incoming):
            self.assertAlmostEqual(item.bar.get_fraction(), .999)
            self.assertIn("99%", item.detail.get_text())
            self.assertIn("1:03:05", item.detail.get_text())
            self.assertFalse(item.spinner.get_spinning())
        sent.cancel.emit("clicked")
        self.pipe.post.assert_called_with("pause", id="case", outgoing=True)
        incoming.cancel.emit("clicked")
        self.pipe.post.assert_called_with("pause", id="case")
        for tab in ("send", "inbox"):
            w.stack.set_visible_child_name(tab)
            spin(.15)
            self.assertLessEqual(w.get_width(), 380)

        w.event(dict(event, done=1000, outgoing=True))
        w.event(dict(event, done=1000))
        self.assertIn(expected("delivery confirmation", "подтверждения доставки"), sent.detail.get_text())
        self.assertIn(expected("Verifying and saving", "Проверка и сохранение"), incoming.detail.get_text())
        for item in (sent, incoming):
            self.assertFalse(item.bar.get_visible())
            self.assertTrue(item.spinner.get_spinning())
            self.assertNotIn(expected("remaining", "осталось"), item.detail.get_text())
        self.assertFalse(w.history)
        w.event(dict(meta, type="received"))
        self.assertEqual(len(w.history), 1)
        self.assertFalse(w.progress)
        w.event(dict(meta, type="finished", outgoing=True, message=""))
        self.assertFalse(w.outgoing)

    def test_stalled_progress_survives_inbox_redraw(self):
        w = self.w
        data = dict(id="a", peer="nOne", kind="batch", type="progress", done=512,
                    total=2048, speed=128, eta=12)
        with patch("tailshare.time.monotonic", return_value=100):
            w.event(data)
            w.event(dict(data, outgoing=True))
        self.assertIsNotNone(w.progress_timer)
        with patch("tailshare.time.monotonic", return_value=116):
            w.event(dict(type="offer", id="b", peer="nOne", kind="text", total=10))
            self.assertTrue(w.refresh_progress())
            for item in (w.progress["a"], w.outgoing["a"]):
                self.assertIn(expected("Waiting for data", "Ожидание данных"), item.detail.get_text())
                self.assertTrue(item.detail.has_css_class("warning"))
                self.assertNotIn(expected("remaining", "осталось"), item.detail.get_text())
                self.assertIn("25%", item.detail.get_text())
            w.event(dict(data, done=1024))
            self.assertIn("50%", w.progress["a"].detail.get_text())
            self.assertNotIn(expected("Waiting for data", "Ожидание данных"), w.progress["a"].detail.get_text())
            self.assertIn(expected("Waiting for data", "Ожидание данных"), w.outgoing["a"].detail.get_text())
        w.event(dict(type="disconnected"))
        self.assertIsNone(w.progress_timer)
        self.assertFalse(w.progress or w.outgoing)

    def test_zero_total_is_indeterminate(self):
        self.w.event(dict(type="progress", id="empty", peer="nOne", kind="file", done=0, total=0))
        item = self.w.progress["empty"]
        self.assertTrue(item.spinner.get_spinning())
        self.assertFalse(item.bar.get_visible())
        self.assertIsNone(self.w.progress_timer)
        self.assertNotIn("%", item.detail.get_text())

    def test_external_selection_requires_explicit_recipient(self):
        w = self.w
        original = w.recipient()
        self.assertTrue(original)
        w.text.get_buffer().set_text("Черновик")
        self.assertTrue(w.stage_files([Gio.File.new_for_path(__file__)]))
        for _ in range(2):
            w.event(PEERS)
            self.assertIsNone(w.recipient())
            w.review_selection()
            self.assertIsNone(w.get_visible_dialog())
        self.assertEqual(w.text.get_buffer().get_char_count(), len("Черновик"))
        # Reconnect or cold start with files staged before the session is ready.
        w.event(READY)
        w.event(dict(type="peers", peers=[]))
        w.event(PEERS)
        self.assertIsNone(w.recipient())
        self.assertEqual(len(w.peers), 3)
        w.target.set_selected(1)
        self.assertEqual(w.recipient(), original)
        w.event(dict(type="peers", peers=list(reversed(PEERS["peers"]))))
        self.assertEqual(w.recipient(), original)
        self.pipe.post.assert_called_once_with("connect", ip="")

    def test_external_selection(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "-one file"
            path.write_text("one")
            link = Path(tmp) / "link"
            link.symlink_to(path)
            self.assertFalse(self.w.stage_files([Gio.File.new_for_uri("smb://example.org/a")]))
            self.assertTrue(self.w.stage_files([Gio.File.new_for_path(str(link))]))
            self.assertFalse(self.w.recipient())
            self.w.target.set_selected(1)
            self.w.review_selection()
            self.assertIsNone(self.w.get_visible_dialog())
            self.w.discard_selection()
            self.assertTrue(self.w.stage_files([Gio.File.new_for_path(str(path))]))
            self.assertFalse(self.w.stage_files([Gio.File.new_for_path(tmp)]))
            self.assertFalse(self.w.recipient())
            self.w.target.set_selected(1)
            self.w.review_selection()
            dialog = self.w.get_visible_dialog()
            self.assertEqual(dialog.get_default_response(), "no")
            path.write_text("changed")
            dialog.emit("response", "yes")
            dialog.close()
            spin()
            self.w.review_selection()
            dialog = self.w.get_visible_dialog()
            self.w.target.set_selected(2)
            dialog.emit("response", "yes")
            dialog.close()
            spin()
            self.pipe.post.assert_called_once_with("connect", ip="")
            self.assertEqual(self.w.selection, [str(path)])

    def test_attachment_choices_and_review(self):
        w = self.w
        self.assertFalse(w.attach.get_sensitive())
        for folder, paths, kind, value in (
            (False, ["/tmp/alice.VCF", "/tmp/team.ics"], "text", "Встреча\n<в субботу>"),
            (True, ["/tmp/Фото"], "link", "https://example.org/a?b=1&x=3"),
        ):
            with self.subTest(kind=kind):
                w.text.get_buffer().set_text(value)
                w.link.set_active(kind == "link")
                self.assertTrue(w.attach.get_sensitive())
                previous = self.pipe.post.call_count
                with patch.object(w, "choose", side_effect=lambda mode, fn: fn(paths)) as choose:
                    action = w.attach.get_last_child() if folder else w.attach.get_first_child()
                    action.emit("clicked")
                    self.assertEqual(choose.call_args.args[0], "select_folder" if folder else "open_multiple")
                spin()
                dialog = w.get_visible_dialog()
                self.assertEqual(dialog.get_default_response(), "no")
                self.assertIn(f"001-{kind}.txt", dialog.get_body())
                self.assertIn(expected("Folder", "Папка") if folder else expected("Contacts", "Контакты"), dialog.get_body())
                self.assertEqual(dialog.get_extra_child().get_child().get_child().get_text(), value)
                w.text.get_buffer().set_text("Подменённый черновик")
                self.assertEqual(self.pipe.post.call_count, previous)
                dialog.emit("response", "yes")
                dialog.close()
                spin()
                self.assertEqual(self.pipe.post.call_count, previous + 1)
                self.pipe.post.assert_called_with("bundle", paths=paths, parts=[dict(kind=kind, value=value)],
                                                  id="nOne", fp=FP)

    def test_attachment_is_opt_in(self):
        w = self.w
        w.text.get_buffer().set_text("не отправлять")
        with patch.object(w, "choose", side_effect=lambda mode, fn: fn(["/tmp/test.png"])):
            w.files(False)
            dialog = w.get_visible_dialog()
            self.assertIsNone(dialog.get_extra_child())
            dialog.emit("response", "yes")
            dialog.close()
            spin()
            self.pipe.post.assert_called_with("file", value="/tmp/test.png", id="nOne", fp=FP)
            count = self.pipe.post.call_count
            for action in ("cancel", "different peer", "disconnect"):
                w.files(False, with_message=True)
                dialog = w.get_visible_dialog()
                if action == "different peer":
                    w.target.set_selected(1)
                elif action == "disconnect":
                    w.event(dict(type="disconnected"))
                dialog.emit("response", "no" if action == "cancel" else "yes")
                dialog.close()
                spin()
                self.assertEqual(self.pipe.post.call_count, count)
                if action == "different peer":
                    w.target.set_selected(0)

    def test_attachment_limits(self):
        w = self.w
        with patch.object(w, "choose") as choose:
            for is_link, text in ((False, ""), (True, "file:///tmp/x"),
                                  (True, "https://example.org/" + "x" * 16384), (False, "я" * 32769)):
                w.link.set_active(is_link)
                w.text.get_buffer().set_text(text)
                w.files(False, with_message=True)
            choose.assert_not_called()
        w.link.set_active(False)
        w.text.get_buffer().set_text("x" * 65536)
        for paths in (["/tmp/001-TEXT.TXT"], ["/tmp/x"] * 4096, ["/tmp/" + "x" * 240] * 2000):
            with patch.object(w, "choose", side_effect=lambda mode, fn: fn(paths)):
                w.files(False, with_message=True)
                self.assertIsNone(w.get_visible_dialog())
        self.pipe.post.assert_called_once_with("connect", ip="")

    def test_file_hints_never_open(self):
        for name, kind in (("x.VCF", expected("Contacts", "Контакты")),
                           ("x.ics", expected("Calendar", "Календарь")),
                           ("x.ogg", expected("Audio", "Аудио")),
                           ("x.MP4", expected("Video", "Видео")),
                           ("x.geojson", expected("Location", "Геоданные")),
                           ("x.md", expected("Note", "Заметка"))):
            self.assertIn(kind, file_hint(name))
        self.assertFalse(file_hint("a.vcf.exe"))
        with patch("tailshare.Gio.AppInfo.launch_default_for_uri") as launch:
            self.w.event(dict(type="received", id="x", peer="nOne", kind="file", name="x.VCF", total=10))
            self.w.event(dict(type="received", id="y", peer="nOne", kind="batch", count=2, total=100))
            launch.assert_not_called()
            self.pipe.post.assert_called_once_with("connect", ip="")

    def test_p4_batch_and_settings(self):
        paths = ["/tmp/test.png", "/tmp/file"]
        with patch.object(self.w, "choose", side_effect=lambda mode, fn: fn(paths)), \
             patch.object(self.w, "confirm", side_effect=lambda title, details, yes, fn: fn()):
            self.w.files(False)
            self.pipe.post.assert_called_with("files", paths=paths, id="nOne", fp=FP)
            self.w.quota.set_value(1 << 20)
            self.w.rate.set_value(1234)
            self.w.apply_limits()
            self.pipe.post.assert_called_with("settings", quota=1 << 40, rate=1234 << 10, streams=0, eco=False, compression=False, quic=False, prehash=False, ram=0, disk=0, prefetch=False)

    def test_streams_and_low_power(self):
        w = self.w
        w.event(dict(READY, streams=32, eco=True))
        self.assertTrue(w.eco.get_active())
        self.assertEqual(w.streams.get_value(), 32)
        self.assertFalse(w.apply.get_sensitive())
        with patch.object(w, "confirm", side_effect=lambda title, details, yes, fn: fn()):
            w.eco.set_active(False)
            self.assertTrue(w.apply.get_sensitive())
            w.apply_limits()
            self.pipe.post.assert_called_with("settings", quota=8 << 30, rate=0, streams=32, eco=False, compression=False, quic=False, prehash=False, ram=0, disk=0, prefetch=False)
            w.eco.set_active(True)
            w.streams.set_value(0)
            self.assertTrue(w.apply.get_sensitive())
            w.apply_limits()
            self.pipe.post.assert_called_with("settings", quota=8 << 30, rate=0, streams=0, eco=True, compression=False, quic=False, prehash=False, ram=0, disk=0, prefetch=False)

    def test_clipboard_manual(self):
        # No real clipboard reads in the test. Only use an isolated fake sink.
        with patch.object(self.w, "get_clipboard") as sink:
            self.w.event(dict(type="received", id="x", peer="nOne", kind="text", value="abc", total=3))
            sink.assert_not_called()
            self.w.copy("abc")
            sink.return_value.set.assert_called_once_with("abc")


class BridgeTest(unittest.TestCase):
    def test_invalid_frame(self):
        import io
        for line in (b"[]\n", b'{"ok":1}', b"x" * (Bridge.MAX_FRAME + 2)):
            pipe = Bridge.__new__(Bridge)
            pipe.closed = False
            pipe.proc = Mock(stdout=io.BytesIO(line))
            with patch("tailshare.GLib.idle_add") as callback:
                pipe.read()
                callback.assert_called_once_with(pipe.dispatch, {"type": "closed"})

    def test_stdio(self):
        events = []
        with tempfile.TemporaryDirectory() as root:
            binary = Path(root) / "tailshare"
            binary.write_text(f"#!{sys.executable}\nimport sys\nassert sys.argv[1:] == ['ui']\n"
                              "for line in sys.stdin:\n print(line.strip(),flush=True)\n")
            binary.chmod(0o700)
            pipe = Bridge(binary, events.append)
            try:
                value = 'Юникод\n"quotes" \\ $HOME'
                self.assertFalse(pipe.post("decode", value="a" * (512 << 10)))
                self.assertFalse(pipe.post("file", value="invalid\udcff"))
                self.assertTrue(pipe.post("text", value=value))
                spin(.25)
                self.assertEqual(events, [{"cmd": "text", "value": value}])
            finally:
                pipe.close()
            self.assertEqual(pipe.proc.returncode, 0)
