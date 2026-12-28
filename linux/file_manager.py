#!/usr/bin/python3
"""Optional per-user GNOME launchers. Never change MIME defaults."""
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import stat
import sys
import tempfile

from tailshare_i18n import tr


def launchers(root, script):
    if not root.is_absolute() or not script.is_absolute():
        raise ValueError(tr("Absolute paths are required"))
    # Keep the desktop Exec field unambiguous in both desktop-entry parsers
    # and GLib. There is no shell between the launcher and Python.
    if any(c in str(script) for c in '\\"$%\x60') or not str(script).isprintable():
        raise ValueError(tr("Move the app to a folder without special characters"))
    desktop = f"""[Desktop Entry]
Type=Application
Name=TailShare
Comment=Review files and choose a trusted recipient
Comment[ru]=Проверить файлы и выбрать доверенное устройство
Icon=io.github.bropines.TailShare
Exec=/usr/bin/python3 "{script}" -- %F
Terminal=false
Categories=Network;FileTransfer;
MimeType=application/octet-stream;inode/directory;text/plain;image/png;image/jpeg;application/pdf;application/zip;audio/mpeg;video/mp4;text/vcard;text/calendar;
"""
    # Nautilus passes selected local names as individual arguments. Do not
    # split newline-separated environment variables or expand shell syntax.
    action = f"""#!/usr/bin/python3
import os
import sys
from urllib.parse import urlsplit
uri = urlsplit(os.environ.get("NAUTILUS_SCRIPT_CURRENT_URI", ""))
if len(sys.argv) > 1 and uri.scheme == "file" and not uri.netloc:
    paths = [os.path.abspath(p) for p in sys.argv[1:]]
    os.execv("/usr/bin/python3", ["python3", {str(script)!r}, "--", *paths])
"""
    return [(root / "applications/io.github.bropines.TailShare.desktop", desktop.encode(), 0o644),
            (root / "nautilus/scripts/TailShare", action.encode(), 0o755)]


# Icons shipped before we started recording installed hashes.
LEGACY_ICONS = {
    "io.github.bropines.TailShare.svg": "7dbc1c245b76d6a9d07d739502be8c0bb39a1e4c3db9ae41b4c3ee399af4e5d7",
    "io.github.bropines.TailShare-symbolic.svg": "deb7ae6d859e318a475476e5d1cb9833768184b4bcad77bdc845ec0406a2bc7b",
}


def existing(root, path):
    if path.parent.resolve() != root.resolve() / path.parent.relative_to(root):
        raise ValueError(tr("Invalid symbolic link in the path — {path}", path=path))
    try:
        info = path.lstat()
    except FileNotFoundError:
        return None
    if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_size > 1024 * 1024:
        raise ValueError(tr("Invalid file — {path}", path=path))
    return path.read_bytes(), stat.S_IMODE(info.st_mode)


def write_item(path, item, replace):
    if item is None:
        path.unlink()
        return
    data, mode = item
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    f = tempfile.NamedTemporaryFile(dir=path.parent, delete=False)
    tmp = Path(f.name)
    try:
        with f:
            f.write(data)
            os.fchmod(f.fileno(), mode)
        if replace:
            os.replace(tmp, path)
        else:
            os.link(tmp, path)
    finally:
        tmp.unlink(missing_ok=True)


def update(root, script, install):
    items = launchers(root, script)
    for folder, suffix in (("scalable", ""), ("symbolic", "-symbolic")):
        name = f"io.github.bropines.TailShare{suffix}.svg"
        path = root / "icons/hicolor" / folder / "apps" / name
        items.append((path, Path(__file__).with_name(name).read_bytes(), 0o644))
    if install and not (script.is_file() and os.access(script.with_name("tailshare"), os.X_OK)):
        raise ValueError(tr("Keep tailshare.py and the tailshare executable in the same folder"))

    # Only use hashes for the fixed targets above. Never take paths from disk.
    receipt = root / "tailshare/launchers-v1.json"
    previous = existing(root, receipt)
    hashes = {str(p.relative_to(root)): sha256(data).hexdigest() for p, data, _ in items}
    recorded = {}
    if previous:
        doc = json.loads(previous[0])
        if (not isinstance(doc, dict) or doc.get("script") != str(script)
                or not isinstance(doc.get("files"), dict) or doc["files"].keys() != hashes.keys()
                or not all(isinstance(h, str) and re.fullmatch("[0-9a-f]{64}", h)
                           for h in doc["files"].values())):
            raise ValueError(tr("Unrecognized or damaged installation record — {path}", path=receipt))
        recorded = doc["files"]

    changes = []
    for path, data, mode in items:
        old = existing(root, path)
        if old and old[0] != data:
            digest = sha256(old[0]).hexdigest()
            if previous:
                owned = digest == recorded[str(path.relative_to(root))]
            else:
                owned = (digest == LEGACY_ICONS.get(path.name) or
                         (path == items[0][0] and old[0] == data.replace(
                             b"Icon=io.github.bropines.TailShare", b"Icon=mail-send")))
            if not owned:
                raise ValueError(tr("File does not belong to this installation and was left untouched — {path}", path=path))
        changes.append((path, old, (data, mode) if install else None))
    manifest = json.dumps({"script": str(script), "files": hashes}, sort_keys=True).encode()
    changes.append((receipt, previous, (manifest, 0o600) if install else None))

    applied = []
    try:
        for path, old, new in changes:
            if old != new:
                write_item(path, new, old is not None)
                applied.append((path, old, new))
    except Exception:
        for path, old, new in reversed(applied):
            write_item(path, old, new is not None)
        raise


def main():
    if sys.argv[1:] not in (["install"], ["uninstall"]):
        help_requested = sys.argv[1:] in (["--help"], ["-h"])
        stream = sys.stdout if help_requested else sys.stderr
        print(tr("Set up or remove TailShare in GNOME Files."), file=stream)
        print(tr("Usage"), "file_manager.py {install,uninstall}", file=stream)
        sys.exit(0 if help_requested else 2)
    root = Path(os.environ.get("XDG_DATA_HOME") or Path.home() / ".local/share")
    try:
        update(root, Path(__file__).resolve().with_name("tailshare.py"), sys.argv[1] == "install")
    except OSError as err:
        sys.exit(f"{tr('File operation failed')} — {err}")
    except (json.JSONDecodeError, UnicodeDecodeError):
        sys.exit(tr("Invalid installation record"))
    except ValueError as err:
        sys.exit(str(err))
    print(tr("Done"))


if __name__ == "__main__":
    main()
