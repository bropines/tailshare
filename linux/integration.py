"""Two real Go companions and two GNOME windows inside test-isolated.sh."""
import base64
import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import time
from unittest.mock import patch

from tailshare_i18n import tr
from tailshare import Adw, Gdk, GLib, TailShare, Window

BACKEND = Path(os.environ.get("TEST_BACKEND") or Path(__file__).resolve().parent.parent / "dist/tailshare-linux-amd64")


def wait_until(check, timeout=10):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        GLib.MainContext.default().iteration(False)
        if check():
            return
        time.sleep(.002)
    raise RuntimeError(f"timeout waiting for line {check.__code__.co_firstlineno}")


def exercise_large(first, second, tmp):
    # Execute only through test-isolated.sh in a private, disposable network namespace.
    host = os.environ.get("TAILSHARE_HOST_NETNS")
    if not host or os.readlink("/proc/self/ns/net") == host:
        raise RuntimeError("Need a separate network namespace")
    first.post("settings", quota=1 << 40, rate=32 << 20)
    wait_until(lambda: first.session and first.session["rate"] == 32 << 20 and first.recipient())
    source, dest = tmp / "large.bin", tmp / "received.bin"
    size = (2 << 30) + 12345
    with source.open("wb") as file:
        for i in range(0, size, 4 << 20):
            file.seek(i)
            file.write(i.to_bytes(8, "little"))
        file.truncate(size)
    first.post("file", value=str(source), **first.recipient())
    wait_until(lambda: second.pending, 60)
    offer = next(iter(second.pending.values()))
    assert offer["total"] == size
    ident = offer["id"]
    second.post("accept", id=ident)
    wait_until(lambda: second.pending[ident]["done"] >= 96 << 20, 30)
    before = second.pending[ident]["done"]
    # Leave only the dummy LAN interface up. The two local addresses route over lo.
    subprocess.run(["ip", "link", "set", "lo", "down"], check=True)
    try:
        until = time.monotonic() + 3
        wait_until(lambda: time.monotonic() >= until)
        plateau = second.pending[ident]["done"]
        # Outlast the chunk read timeout, forcing senders to reconnect.
        wait_until(lambda: time.monotonic() >= until + 28, 35)
        assert plateau == second.pending[ident]["done"], "transfer did not pause"
        assert tr(" · Waiting for data…") in second.progress[ident].detail.get_text()
        assert tr(" · Waiting for data…") in next(iter(first.outgoing.values())).detail.get_text()
    finally:
        subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
    wait_until(lambda: second.pending[ident]["done"] > plateau, 60)
    assert tr(" · Waiting for data…") not in second.progress[ident].detail.get_text()
    wait_until(lambda: not first.outgoing and second.history[0]["id"] == ident, 180)
    second.post("save", id=ident, value=str(dest))
    wait_until(lambda: dest.exists() and dest.stat().st_size == size, 60)
    with source.open("rb") as a, dest.open("rb") as b:
        expected = hashlib.file_digest(a, "sha256").hexdigest()
        assert expected == hashlib.file_digest(b, "sha256").hexdigest()
    print(f"PASS: {size} bytes, pause at {before}–{plateau} bytes, single consent, SHA256 {expected}")


def setup(app, backend):
    if not app.get_windows():
        app.activate()
        w = app.window
    else:
        w = Window(app, backend)
        w.present()
    wait_until(lambda: w.stack.get_visible_child_name() == "network" and len(w.addresses) == 2)
    return w


def exercise(first, second, tmp):
    first.connect_to("192.168.11.1")
    second.connect_to("192.168.11.2")
    wait_until(lambda: first.session and second.session)
    first.post("settings", quota=1 << 40, rate=1 << 20)
    wait_until(lambda: first.session and first.session["quota"] == 1 << 40)
    assert first.quota.get_value() == 1 << 20 and first.rate.get_value() == 1024
    qr = tmp / "qr.png"
    for src, dst in ((first, second), (second, first)):
        qr.write_bytes(base64.b64decode(src.session["qr"]))
        dst.post("decode-image", value=str(qr))
        wait_until(lambda: dst.get_visible_dialog() is not None)
        assert not dst.recipient()
        dst.get_visible_dialog().emit("response", "yes")
        dst.get_visible_dialog().close()
        wait_until(lambda: any(p.get("fp") == src.session["fp"] for p in dst.peers))
        dst.target.set_selected(next(i for i, p in enumerate(dst.peers) if p.get("fp") == src.session["fp"]))
        assert dst.recipient()["fp"] == src.session["fp"]
    message = "Тест GNOME\nс переносом строки"
    first.text.get_buffer().set_text(message)
    first.send.emit("clicked")
    wait_until(lambda: second.pending)
    offer = next(iter(second.pending.values()))
    assert not offer["value"]
    second.post("accept", id=offer["id"])
    wait_until(lambda: second.history)
    assert second.history[0]["value"] == message
    folder = tmp / "Галерея"
    folder.mkdir()
    (folder / "nested").mkdir()
    (folder / "empty").mkdir()
    (folder / "nested" / "test.txt").write_text(message)
    second.post("folder", value=str(folder), **second.recipient())
    wait_until(lambda: first.pending)
    first.post("accept", id=next(iter(first.pending)))
    wait_until(lambda: first.history)
    output = tmp / "export"
    assert first.history[0]["kind"] == "batch"
    first.post("save", id=first.history[0]["id"], value=str(output))
    result = output / folder.name
    wait_until(lambda: (result / "nested" / "test.txt").is_file() and
               (result / "nested" / "test.txt").stat().st_size == len(message.encode()))
    assert (result / "nested" / "test.txt").read_text() == message and (result / "empty").is_dir()

    # Start a throttled transfer. A new link must arrive before these files finish.
    files = [tmp / f"part-{i}.txt" for i in range(2)]
    for i, f in enumerate(files):
        f.write_bytes(bytes([65+i]) * (2 << 20))
    first.post("files", paths=[str(f) for f in files], **first.recipient())
    wait_until(lambda: second.pending)
    batch = next(iter(second.pending.values()))
    assert batch["kind"] == "batch" and batch["count"] == 2
    second.post("accept", id=batch["id"])
    wait_until(lambda: first.outgoing)
    link = "tg://resolve?domain=test"
    first.post("send", value=link, **first.recipient())
    wait_until(lambda: any(e["kind"] == "link" for e in second.pending.values()))
    offer = next(e for e in second.pending.values() if e["kind"] == "link")
    second.post("accept", id=offer["id"])
    wait_until(lambda: second.history[0]["kind"] == "link")
    assert batch["id"] in second.pending and second.history[0]["value"] == link
    wait_until(lambda: second.history[0]["kind"] == "batch" and not first.outgoing)
    second.post("save", id=second.history[0]["id"], value=str(tmp / "saved"))
    wait_until(lambda: all((tmp / "saved" / f.name).exists() and (tmp / "saved" / f.name).stat().st_size == (2 << 20)
                           for f in files))
    assert all(f.read_bytes() == (tmp / "saved" / f.name).read_bytes() for f in files)

    # Provide a synthetic texture to the preview so this test never reads the user's clipboard.
    texture = Gdk.Texture.new_from_filename(str(qr))
    first.review_image(first.recipient(), texture)
    wait_until(lambda: first.get_visible_dialog() is not None)
    first.get_visible_dialog().emit("response", "yes")
    first.get_visible_dialog().close()
    wait_until(lambda: second.pending and not first.staged)
    image = next(iter(second.pending.values()))
    assert image["kind"] == "image"
    second.post("accept", id=image["id"])
    wait_until(lambda: second.history[0]["kind"] == "image")
    # Two independent sends, cancelling one while the other can still finish.
    wait_until(lambda: not first.outgoing)
    for f in files:
        first.post("file", value=str(f), **first.recipient())
    wait_until(lambda: len(second.pending) == 2 and len(first.outgoing) == 2)
    for ident in list(second.pending):
        second.post("accept", id=ident)
    wait_until(lambda: all(e["type"] == "progress" for e in second.pending.values()))
    tag = next(tag for tag, row in first.outgoing.items() if row.get_title() == files[0].name)
    first.post("cancel", id=tag, outgoing=True)
    wait_until(lambda: not first.outgoing and not second.pending)
    assert second.history[0]["name"] == files[1].name

    first.post("text", value="decline", **first.recipient())
    wait_until(lambda: second.pending)
    second.post("reject", id=next(iter(second.pending)))
    wait_until(lambda: not second.pending)
    assert len(second.history) == 5
    # Exercise real actions through the bundle confirmation. Only file picking
    # is stubbed so no portal can expose paths from the host.
    card = tmp / "alice.vcf"
    card.write_bytes(b"BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Alice\r\nEND:VCARD\r\n")
    for path, is_link, text, inline in (
        (card, False, "Для команды\n<пример>", "001-text.txt"),
        (folder, True, "https://example.org/a?x=3&y=4", "001-link.txt"),
    ):
        first.text.get_buffer().set_text(text)
        first.link.set_active(is_link)
        with patch.object(first, "choose", side_effect=lambda mode, fn: fn([str(path)])):
            action = first.attach.get_last_child() if path.is_dir() else first.attach.get_first_child()
            action.emit("clicked")
        wait_until(lambda: first.get_visible_dialog() is not None)
        first.get_visible_dialog().emit("response", "yes")
        first.get_visible_dialog().close()
        wait_until(lambda: second.pending)
        offer, = second.pending.values()
        assert offer["kind"] == "batch" and not offer["value"]
        second.post("accept", id=offer["id"])
        wait_until(lambda: not first.outgoing and second.history[0]["id"] == offer["id"])
        assert not second.pending
        target = tmp / ("bundle-" + path.name)
        second.post("save", id=offer["id"], value=str(target))
        attached = target / path.name / "nested/test.txt" if path.is_dir() else target / path.name
        expected = message.encode() if path.is_dir() else card.read_bytes()
        wait_until(lambda: (target / inline).exists() and (target / inline).read_bytes() == text.encode()
                   and attached.exists() and attached.read_bytes() == expected)
    # Send absolute local paths from a second process via this private session bus.
    # No operation may start while the selection is awaiting review.
    with subprocess.Popen(["/usr/bin/python3", "-B", str(Path(__file__).with_name("tailshare.py")),
                           "--", str(card), str(folder)]) as sender:
        wait_until(lambda: sender.poll() is not None, 10)
        assert sender.returncode == 0
    wait_until(lambda: first.selection)
    assert first.selection == [str(card), str(folder)]
    assert not first.outgoing and not second.pending
    assert not first.recipient()
    before = first.peers
    first.post("peers")
    wait_until(lambda: first.peers is not before)
    assert not first.recipient()
    first.target.set_selected(next(i for i, p in enumerate(first.peers) if p.get("fp") == second.session["fp"]))
    assert first.recipient()["fp"] == second.session["fp"]
    first.review_selection()
    wait_until(lambda: first.get_visible_dialog() is not None)
    first.get_visible_dialog().emit("response", "yes")
    first.get_visible_dialog().close()
    wait_until(lambda: second.pending)
    incoming, = second.pending.values()
    assert incoming["kind"] == "batch" and first.selection is None
    second.post("accept", id=incoming["id"])
    wait_until(lambda: not first.outgoing and second.history[0]["id"] == incoming["id"])
    target = tmp / "file-manager"
    second.post("save", id=incoming["id"], value=str(target))
    wait_until(lambda: (target / card.name).exists() and (target / folder.name / "nested/test.txt").exists()
               and (target / card.name).read_bytes() == card.read_bytes()
               and (target / folder.name / "nested/test.txt").read_text() == message)
    print("PASS: GNOME second launch, local file + folder preview and approved transfer")
    print("PASS: GNOME text with vCard and link with folder, one consent per bundle, verified exports")
    print("PASS: GNOME QR, limits, text, direct tree, parallel batch + priority link, export, image, independent cancellation and rejection")


if __name__ == "__main__":
    import socket
    if {name for _, name in socket.if_nameindex()} != {"lo", "test0"}:
        raise RuntimeError("Run via test-isolated.sh")
    Adw.init()
    app = TailShare(BACKEND)
    app.register(None)
    if app.get_is_remote():
        raise RuntimeError("Run with a private dbus-run-session")
    with tempfile.TemporaryDirectory() as root:
        tmp = Path(root)
        os.environ["XDG_CONFIG_HOME"] = root
        windows = []
        try:
            for i in range(2):
                windows.append(setup(app, BACKEND))
            exercise(*windows, tmp)
            if os.environ.get("TAILSHARE_TEST_LARGE") == "1":
                exercise_large(*windows, tmp)
        finally:
            for window in windows:
                window.close()
