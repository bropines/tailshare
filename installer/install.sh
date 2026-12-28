#!/bin/sh
# Generated per release. On macOS use Apple's ditto to preserve bundle metadata.
set -eu
umask 077
fail() { printf '%s\n' "$*" >&2; exit 1; }
tag='@TAG@'
action=${1:-install}
case "$action" in install|verify|uninstall) ;; *) fail "usage: install.sh [install|verify|uninstall] [local-assets-dir]";; esac
case "$HOME" in /*) ;; *) fail 'HOME must be absolute';; esac
[ "$HOME" != / ] && [ "$(id -u)" != 0 ] || fail 'Run as your desktop user, without sudo.'
system=$(uname -s)
arch=$(uname -m)
case "$system/$arch" in
 Linux/x86_64)
    stem=tailshare-linux-amd64-gnome
    name=$stem.tar.gz
    expected='@LINUX@'
    parent="$HOME/.local/opt"
    app="$parent/tailshare"
    ;;
 Darwin/arm64|Darwin/x86_64)
    # A translated Intel shell may be running on Apple Silicon.
    if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then arch=arm64; fi
    name="TailShare-macOS-$arch.zip"
    case "$arch" in arm64) expected='@ARM64@';; *) expected='@INTEL@';; esac
    parent="$HOME/Applications"
    app="$parent/TailShare.app"
    ;;
 *) fail "Unsupported desktop: $system/$arch";;
esac
exists() { [ -e "$1" ] || [ -L "$1" ]; }
owned() {
    [ -d "$app" ] && [ ! -L "$app" ] || return 1
    if [ "$system" = Linux ]; then
        [ -f "$app/.tailshare-install" ] && [ "$(cat "$app/.tailshare-install")" = io.github.bropines.tailshare ]
    else
        [ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$app/Contents/Info.plist")" = io.github.bropines.tailshare.mac ]
    fi
}
link="$HOME/.local/bin/tailshare"
ours() { [ -L "$link" ] && [ "$(readlink "$link")" = "$app/tailshare" ]; }
if [ "$action" = uninstall ]; then
    exists "$app" || exit 0
    owned || fail "Refusing to delete unmanaged path: $app"
    if [ "$system" = Linux ]; then
        /usr/bin/python3 -B "$app/file_manager.py" uninstall
        if ours; then rm "$link"; fi
    fi
    rm -rf "$app"
    printf 'Removed %s. Profile and inbox preserved.\n' "$app"
    exit 0
fi
printf '%s\n' "$expected" | grep -Eq '^[0-9a-f]{64}$' || fail "No $name in this installer. Use a generated release script."
mkdir -p "$parent"
stage=$(mktemp -d "$parent/.tailshare.XXXXXXXX")
rollback=0
cleanup() {
    if [ "$rollback" = 1 ]; then
        if [ -d "$stage/old" ]; then
            if exists "$app"; then mv "$app" "$stage/new" || return; fi
            mv "$stage/old" "$app" || return
        elif [ -f "$stage/first" ] && owned; then
            mv "$app" "$stage/new" || return
        fi
        if [ -f "$stage/linked" ] && ours; then rm "$link"; fi
    fi
    rm -rf "$stage"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
if [ -n "${2:-}" ]; then
    cp "$2/$name" "$stage/archive"
else
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 2 \
        "https://github.com/bropines/tailshare/releases/download/$tag/$name" -o "$stage/archive"
fi
if [ "$system" = Linux ]; then actual=$(sha256sum "$stage/archive"); else actual=$(shasum -a 256 "$stage/archive"); fi
[ "${actual%% *}" = "$expected" ] || fail 'TailShare SHA-256 mismatch'
printf 'TailShare %s SHA-256 OK\n' "$tag"
[ "$action" = install ] || exit 0
if exists "$app"; then owned || fail "Refusing to replace unmanaged path: $app"; fi
if [ "$system" = Linux ]; then
    /usr/bin/python3 -B -c 'import gi
gi.require_version("Gtk","4.0")
gi.require_version("Adw","1")
from gi.repository import Gtk, Adw
assert Gtk.get_minor_version() >= 10 and Adw.get_minor_version() >= 5' || fail 'Install PyGObject, GTK 4.10+ and libadwaita 1.5+ first.'
    tar -xzf "$stage/archive" -C "$stage" --no-same-owner
    src="$stage/$stem"
    [ -x "$src/tailshare" ] && [ -f "$src/tailshare.py" ] && [ -f "$src/file_manager.py" ] && [ -f "$src/tailshare_i18n.py" ] || fail 'Incomplete GNOME bundle'
    printf '%s\n' io.github.bropines.tailshare >"$src/.tailshare-install"
    mkdir -p "$HOME/.local/bin"
    if exists "$link"; then ours || fail "Refusing to replace $link"; fi
else
    ditto -x -k "$stage/archive" "$stage"
    src="$stage/TailShare.app"
    codesign --verify --deep --strict "$src"
    [ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$src/Contents/Info.plist")" = io.github.bropines.tailshare.mac ] || fail 'Unexpected app ID'
    [ -x "$src/Contents/MacOS/TailShare" ] && [ -x "$src/Contents/Helpers/tailshare" ] || fail 'Incomplete app'
fi
rollback=1
if exists "$app"; then mv "$app" "$stage/old"; else touch "$stage/first"; fi
mv "$src" "$app"
if [ "$system" = Linux ]; then
    if ! ours; then ln -s "$app/tailshare" "$link"; touch "$stage/linked"; fi
    /usr/bin/python3 -B "$app/file_manager.py" install
fi
rollback=0
printf 'Installed %s\n' "$app"
