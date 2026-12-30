#!/bin/sh
set -eu
cd "$(dirname "$0")"
out=${1:-"$PWD/../dist/window-test"}
mkdir -p "$out"
tmp=$(mktemp -d)
trap 'rm -r "$tmp"' EXIT
sed '/^@main$/d' Sources/TailShare.swift > "$tmp/Panes.swift"
xcrun swiftc -swift-version 5 -parse-as-library Sources/Language.swift Sources/Wire.swift Sources/Tools.swift Sources/Drive.swift Sources/SharedDraft.swift Sources/Model.swift Sources/DrivePane.swift Sources/ToolsPane.swift "$tmp/Panes.swift" Tests/Window.swift -o "$tmp/RenderWindow"
cd "$out"
"$tmp/RenderWindow" ru
"$tmp/RenderWindow" en
