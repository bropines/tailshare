#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
for arch in arm64 x86_64; do
    sh macos/build.sh "$arch"
    ditto -c -k --keepParent "dist/macos-$arch/TailShare.app" "dist/TailShare-macOS-$arch.zip"
done
(cd dist && shasum -a 256 TailShare-macOS-arm64.zip TailShare-macOS-x86_64.zip >SHA256SUMS.macOS)
