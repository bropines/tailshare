#!/bin/sh
set -eu
dist=$(cd "${1:-dist/review}" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/home with spaces"
export XDG_DATA_HOME="$HOME/.local/share"
mkdir -p "$HOME/.local/bin"
run() { sh "$dist/install.sh" "$1" "$dist"; }
run verify
name=tailshare-linux-amd64-gnome.tar.gz
echo broken >"$tmp/$name"
if sh "$dist/install.sh" verify "$tmp"; then exit 1; fi
echo keep >"$HOME/.local/bin/tailshare"
if run install; then exit 1; fi
test "$(cat "$HOME/.local/bin/tailshare")" = keep
rm "$HOME/.local/bin/tailshare"
run install
app="$HOME/.local/opt/tailshare"
"$HOME/.local/bin/tailshare" --version
test -x "$app/tailshare.py"
run install
desktop="$XDG_DATA_HOME/applications/io.github.bropines.TailShare.desktop"
cp "$desktop" "$tmp/desktop"
echo modified >"$desktop"
if run install; then exit 1; fi
test "$(cat "$desktop")" = modified
test -x "$HOME/.local/bin/tailshare"
cp "$tmp/desktop" "$desktop"
run uninstall
test ! -d "$app"
test ! -L "$HOME/.local/bin/tailshare"
test ! -e "$desktop"
echo 'PASS: hashes, conflict, install, upgrade, rollback, uninstall'
