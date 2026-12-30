#!/bin/sh
set -eu
cd "$(dirname "$0")"
export ANDROID_HOME="${ANDROID_HOME:-$HOME/android-sdk}"
export ANDROID_NDK_HOME="${ANDROID_NDK_HOME:-$ANDROID_HOME/ndk/28.2.13676358}"
export GOTOOLCHAIN=go1.27.5
export GOWORK=off
export GOROOT="$(go env GOROOT)"
mkdir -p build/notices build/bin
export PATH="$PWD/build/bin:$GOROOT/bin:$PATH"
(
    cd bridge
    for cmd in gomobile gobind; do
        go build -mod=readonly -o "../build/bin/$cmd" "golang.org/x/mobile/cmd/$cmd"
    done
    go test -race -count=1 ./...
    gomobile bind -ldflags="-s -w" -trimpath -target="android/amd64,android/arm64" -androidapi 26 -o ../build/bridge.aar .
    install -m 644 "$(go list -m -f '{{.Dir}}' golang.org/x/mobile)/LICENSE" ../build/notices/mobile.txt
)
install -m 644 ../LICENSES/AGPL-3.0-only.txt ../LICENSES/BSD-3-Clause.txt notices/*.txt build/notices/
install -m 644 "$GOROOT/LICENSE" build/notices/go.txt
if [ "$#" = 0 ]; then set -- :app:testDebugUnitTest :app:assembleDebug; fi
exec "${GRADLE:-gradle}" "$@"
