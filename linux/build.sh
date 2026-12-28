#!/bin/sh
# Package the same Go companion already built for Linux by desktop/build.sh.
set -eu
cd "$(dirname "$0")"
out=../dist
name=tailshare-linux-amd64-gnome
tmp=$(mktemp -d)
cleanup() {
  rm -f "$tmp/$name/TailShare-Legal.zip" "$tmp/$name/tailshare" "$tmp/$name/tailshare.py" "$tmp/$name/README.md" "$tmp/$name/README.ru.md" "$tmp/$name/file_manager.py" "$tmp/$name/tailshare_i18n.py"
  rm -f "$tmp/$name"/io.github.bropines.TailShare*.svg
  rmdir "$tmp/$name" "$tmp"
}
trap cleanup EXIT
mkdir "$tmp/$name"
python3 ../installer/legal.py "$tmp/$name"
(cd "$out" && grep '  tailshare-linux-amd64$' SHA256SUMS | sha256sum -c -)
install -m 755 "$out/tailshare-linux-amd64" "$tmp/$name/tailshare"
install -m 755 tailshare.py "$tmp/$name/tailshare.py"
install -m 644 README.md README.ru.md file_manager.py tailshare_i18n.py io.github.bropines.TailShare.svg io.github.bropines.TailShare-symbolic.svg "$tmp/$name/"
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime='@0' -C "$tmp" -czf "$out/$name.tar.gz" "$name"
(cd "$out" && sha256sum "$name.tar.gz" > SHA256SUMS.gnome && sha256sum -c SHA256SUMS.gnome)
