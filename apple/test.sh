#!/bin/sh
# SPDX-License-Identifier: BSD-3-Clause
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go test ./bridge
go build -buildmode=c-archive -o "$tmp/drive.a" ./bridge
swiftc -frontend -parse -swift-version 5 Sources/*.swift
set --
if [ "$(uname -s)" = Darwin ]; then set -- -framework Security -framework CoreFoundation; fi
swiftc -swift-version 5 -import-objc-header Bridge.h Sources/Drive.swift Tests/main.swift "$tmp/drive.a" "$@" -o "$tmp/check"
"$tmp/check"
if [ "$(uname -s)" = Darwin ]; then
    swiftc -swift-version 5 -typecheck -import-objc-header Bridge.h Sources/*.swift
fi
