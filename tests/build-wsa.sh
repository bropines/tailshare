#!/bin/sh
# Build the isolated Android peer only. Nothing here installs or starts it.
set -eu
: "${ANDROID_NDK_HOME:?Set ANDROID_NDK_HOME to an installed Linux Android NDK}"
cd "$(dirname "$0")/../../tailsocks"
base=$PWD
mkdir -p tmp
cd appctr/tailscale_src
cp go.mod "$base/tmp/tsfixture.mod"
cp go.sum "$base/tmp/tsfixture.sum"
printf '\nrequire github.com/bropines/tailshare v0.0.0\nreplace github.com/bropines/tailshare => %s/../tailshare\n' "$base" >>"$base/tmp/tsfixture.mod"
printf '{"Replace":{"%s/tsnet/tailshare_android_test.go":"%s/../tailshare/tests/wsa_test.go.txt"}}' "$PWD" "$base" >"$base/tmp/tsfixture.json"
export CGO_ENABLED=1 GOOS=android GOARCH=amd64 CC=$ANDROID_NDK_HOME/toolchains/llvm/prebuilt/linux-x86_64/bin/x86_64-linux-android26-clang
go test -c -overlay="$base/tmp/tsfixture.json" -modfile="$base/tmp/tsfixture.mod" -mod=mod -ldflags="-s -w -checklinkname=0" -o "$base/tmp/tsfixture.test" ./tsnet >"$base/tmp/tsfixture-build.log" 2>&1 || { tail -12 "$base/tmp/tsfixture-build.log"; exit 1; }
echo "$base/tmp/tsfixture.test"
