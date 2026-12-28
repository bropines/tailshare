#!/bin/sh
# Build the interactive desktop client without a second Tailscale daemon.
set -eu
cd "$(dirname "$0")"
mkdir -p ../dist
export CGO_ENABLED=0
set --
for platform in windows/amd64 windows/arm64 darwin/arm64 darwin/amd64 linux/amd64; do
    export GOOS="${platform%/*}" GOARCH="${platform#*/}"
    output="../dist/tailshare-$GOOS-$GOARCH"
    if [ "$GOOS" = windows ]; then output="$output.exe"; fi
    go build -trimpath -ldflags="-s -w" -o "$output" .
    wc -c "$output"
    set -- "$@" "${output##*/}"
done

# Only hash artifacts produced in this invocation. Keep Android's manifest separate.
cd ../dist
if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@" >SHA256SUMS.tmp
else
    shasum -a 256 "$@" >SHA256SUMS.tmp
fi
mv SHA256SUMS.tmp SHA256SUMS
