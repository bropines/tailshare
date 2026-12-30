#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
here=$PWD
cd ../../desktop
overlay=$(mktemp)
trap 'rm -f "$overlay"' EXIT
printf '{"Replace":{"%s/cloud_real_windows_test.go":"%s/real.go.txt"}}\n' "$PWD" "$here" >"$overlay"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOPROXY=off go test -mod=readonly -overlay="$overlay" -c -o "$1" .
