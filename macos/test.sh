#!/bin/sh
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -r "$tmp"' EXIT
case "$(uname -m)" in x86_64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) exit 2 ;; esac
./backend.sh "$arch" "$tmp/tailshare"
swiftc -frontend -parse -swift-version 5 Sources/*.swift ShareExtension/*.swift
swiftc -swift-version 5 Sources/Language.swift Sources/Wire.swift Sources/Tools.swift Sources/Drive.swift Sources/SharedDraft.swift Tests/main.swift -o "$tmp/wire-test"
"$tmp/wire-test" "$tmp/tailshare"
if [ "$(uname -s)" = Darwin ]; then
    swiftc -swift-version 5 -parse-as-library -typecheck Sources/*.swift
    sh ShareExtension/build.sh "$(uname -m)" "$tmp/TailShare.app" "$tmp" check
fi
