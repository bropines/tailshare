#!/bin/sh
set -eu
cd "$(dirname "$0")"
if [ "$(uname -s)" != Darwin ]; then
    echo 'Для сборки интерфейса нужны macOS и Apple SDK.' >&2
    exit 1
fi
arch=${1:-$(uname -m)}
case "$arch" in
    x86_64) goarch=amd64 ;;
    arm64) goarch=arm64 ;;
    *) echo 'Usage: ./build.sh [arm64|x86_64]' >&2; exit 1 ;;
esac
mkdir -p "../dist/macos-$arch"
out="$PWD/../dist/macos-$arch/TailShare.app"
stage=$(mktemp -d)
trap 'rm -r "$stage"' EXIT
app="$stage/TailShare.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$app/Contents/Resources" "$stage/TailShare.iconset"
python3 ../installer/legal.py "$app/Contents/Resources"
cp Info.plist "$app/Contents/Info.plist"
for lang in en ru; do
    mkdir -p "$app/Contents/Resources/$lang.lproj"
    for strings in InfoPlist ServicesMenu; do
        plutil -lint "$lang.lproj/$strings.strings"
        cp "$lang.lproj/$strings.strings" "$app/Contents/Resources/$lang.lproj/"
    done
done
plutil -lint "$app/Contents/Info.plist"
xcrun --sdk macosx swift Icon.swift "$stage/TailShare.iconset"
iconutil -c icns -o "$app/Contents/Resources/TailShare.icns" "$stage/TailShare.iconset"
./backend.sh "$goarch" "$app/Contents/Helpers/tailshare"
xcrun swiftc -swift-version 5 -parse-as-library -O -target "$arch-apple-macosx13.0" \
    -sdk "$(xcrun --sdk macosx --show-sdk-path)" Sources/*.swift -o "$app/Contents/MacOS/TailShare"
for file in "$app/Contents/Helpers/tailshare" "$app/Contents/MacOS/TailShare"; do
    lipo "$file" -verify_arch "$arch"
done
case "${TAILSHARE_SHARE_EXTENSION:-0}" in
    0)
        codesign --force --sign - "$app/Contents/Helpers/tailshare"
        codesign --force --sign - "$app" ;;
    1)
        sh ShareExtension/build.sh "$arch" "$app" "$stage" sign ;;
    *) echo "TAILSHARE_SHARE_EXTENSION must be 0 or 1" >&2; exit 2 ;;
esac
codesign --verify --deep --strict --verbose=2 "$app"
if [ -e "$out" ]; then
    echo "Путь уже занят. Переместите старую сборку: $out" >&2
    exit 1
fi
mv "$app" "$out"
printf '%s\n' "$out"
