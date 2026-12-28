#!/bin/sh
# Copy an explicitly requested, verified local artifact or build from source.
set -eu
cd "$(dirname "$0")"
arch=$1
out=$2
case "$arch" in amd64|arm64) ;; *) exit 2 ;; esac
if [ "${TAILSHARE_PREBUILT:-0}" = 1 ]; then
    [ "$(uname -s)" = Darwin ] || exit 2
    file="tailshare-darwin-$arch"
    expected=$(awk -v file="$file" '$2 == file { print $1 }' ../dist/SHA256SUMS)
    actual=$(shasum -a 256 "../dist/$file" | awk '{ print $1 }')
    if [ -z "$actual" ] || [ "$actual" != "$expected" ]; then
        echo "SHA-256 mismatch: $file" >&2
        exit 1
    fi
    cp "../dist/$file" "$out"
    chmod 755 "$out"
else
    cd ../desktop
    CGO_ENABLED=0 GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$out" .
fi
