"""Register or remove the per-user TailShare native messaging host."""
import argparse
import json
import os
from pathlib import Path
import re
import sys

NAME = "io.github.bropines.tailshare"
BROWSERS = {
    # Linux user dir, macOS Application Support dir, Windows vendor key
    "chrome": (".config/google-chrome", "Google/Chrome", r"Google\Chrome"),
    "edge": (".config/microsoft-edge", "Microsoft Edge", r"Microsoft\Edge"),
    "firefox": (".mozilla", "Mozilla", "Mozilla"),
}


def location(browser):
    linux, mac, vendor = BROWSERS[browser]
    if sys.platform == "win32":
        return Path(os.environ["LOCALAPPDATA"]) / "TailShare" / browser / (NAME + ".json")
    if sys.platform == "darwin":
        folder = Path.home() / "Library/Application Support" / mac / "NativeMessagingHosts"
    else:
        folder = Path.home() / linux / ("native-messaging-hosts" if browser == "firefox" else "NativeMessagingHosts")
    return folder / (NAME + ".json")


def registry(browser, path):
    import winreg
    key = rf"Software\{BROWSERS[browser][2]}\NativeMessagingHosts\{NAME}"
    if path:
        with winreg.CreateKey(winreg.HKEY_CURRENT_USER, key) as handle:
            winreg.SetValueEx(handle, "", 0, winreg.REG_SZ, str(path))
    else:
        try:
            winreg.DeleteKey(winreg.HKEY_CURRENT_USER, key)
        except FileNotFoundError:
            pass


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("browser", choices=BROWSERS)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--install", type=Path, metavar="TAILSHARE")
    mode.add_argument("--remove", action="store_true")
    parser.add_argument("--id", help="Chrome or Edge extension ID")
    args = parser.parse_args()
    path = location(args.browser)
    if args.remove:
        if sys.platform == "win32":
            registry(args.browser, None)
        path.unlink(missing_ok=True)
        return
    exe = args.install.resolve()
    if not exe.is_file() or not os.access(exe, os.X_OK):
        parser.error("Provide the installed TailShare executable")
    manifest = dict(name=NAME, description="TailShare", path=str(exe), type="stdio")
    if args.browser == "firefox":
        manifest["allowed_extensions"] = ["tailshare@bropines.github.io"]
    elif re.fullmatch("[a-p]{32}", args.id or ""):
        manifest["allowed_origins"] = [f"chrome-extension://{args.id}/"]
    else:
        parser.error("Copy the 32-letter extension ID into --id")
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(manifest, indent=2), encoding="utf-8")
    if sys.platform == "win32":
        registry(args.browser, path)
    print(path)


if __name__ == "__main__":
    main()
