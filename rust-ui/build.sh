#!/bin/sh
# Cross-build the Windows desktop pair from Linux / WSL with MinGW.
set -eu
cd "$(dirname "$0")"
target=x86_64-pc-windows-gnu
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$PWD/target}"
cargo build --locked --release --target "$target"
mkdir -p ../dist
folder=$(mktemp -d ../dist/pack.XXXXXXXX)
trap 'rm -rf "$folder"' EXIT
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go -C ../desktop build -trimpath -ldflags="-s -w" -o "$PWD/$folder/tailshare.exe" .
cp "$CARGO_TARGET_DIR/$target/release/tailshare-ui.exe" "$folder/"
(cd "$folder" && zip -q -X TailShare-windows-amd64.zip tailshare.exe tailshare-ui.exe)
mv "$folder/TailShare-windows-amd64.zip" ../dist/
(cd ../dist && sha256sum TailShare-windows-amd64.zip >SHA256SUMS.windows)
