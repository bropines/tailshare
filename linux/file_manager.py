#!/usr/bin/python3
"""Optional per-user GNOME launchers. Never change MIME defaults."""
import argparse
import os
from pathlib import Path
import stat
import sys


def launchers(root, script):
    if not root.is_absolute() or not script.is_absolute():
        raise ValueError("Требуются абсолютные пути")
    # Keep the desktop Exec field unambiguous in both desktop-entry parsers
    # and GLib. There is no shell between the launcher and Python.
    if any(c in str(script) for c in '\\"$%\x60') or not str(script).isprintable():
        raise ValueError("Переместите приложение в каталог без служебных символов")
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


def update(root, script, install):
    items = launchers(root, script)
    for folder, suffix in (("scalable", ""), ("symbolic", "-symbolic")):
        name = f"io.github.bropines.TailShare{suffix}.svg"
        path = root / "icons/hicolor" / folder / "apps" / name
        items.append((path, Path(__file__).with_name(name).read_bytes(), 0o644))
    if install and not (script.is_file() and os.access(script.with_name("tailshare"), os.X_OK)):
        raise ValueError("Нужны соседние файлы tailshare.py и исполняемый tailshare")
    created = []
    existing = []
    try:
        for path, data, mode in items:
            if path.parent.resolve() != root.resolve() / path.parent.relative_to(root):
                raise ValueError(f"Недопустимая ссылка в пути — {path}")
            try:
                info = path.lstat()
            except FileNotFoundError:
                if not install:
                    continue
                path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                with path.open("xb") as f:
                    created.append(path)
                    f.write(data)
                    os.fchmod(f.fileno(), mode)
                continue
            # Versions that used the mail-send stock icon can be uninstalled
            # from the same directory without accepting arbitrary desktop files.
            if not install and path == items[0][0] and info.st_size < len(data):
                data = data.replace(b"Icon=io.github.bropines.TailShare", b"Icon=mail-send")
            if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
                    or info.st_size != len(data) or path.read_bytes() != data):
                raise ValueError(f"Файл не принадлежит этой установке, оставлен без изменений — {path}")
            existing.append(path)
        if not install:
            for path in existing:
                path.unlink(missing_ok=True)
    except Exception:
        for path in created:
            path.unlink(missing_ok=True)
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["install", "uninstall"])
    args = parser.parse_args()
    root = Path(os.environ.get("XDG_DATA_HOME") or Path.home() / ".local/share")
    try:
        update(root, Path(__file__).resolve().with_name("tailshare.py"), args.command == "install")
    except (OSError, ValueError) as err:
        sys.exit(str(err))
    print("Готово")


if __name__ == "__main__":
    main()
