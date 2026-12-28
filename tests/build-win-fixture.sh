#!/bin/sh
# Build the isolated Windows peer only. Nothing here installs or starts it.
set -eu
cd "$(dirname "$0")/../../tailsocks"
base=$PWD
mkdir -p tmp
cd appctr/tailscale_src
cp go.mod "$base/tmp/tswinfixture.mod"
cp go.sum "$base/tmp/tswinfixture.sum"
printf '\nrequire github.com/bropines/tailshare v0.0.0\nreplace github.com/bropines/tailshare => %s/../tailshare\n' "$base" >>"$base/tmp/tswinfixture.mod"
printf '{"Replace":{"%s/tsnet/tailshare_windows_test.go":"%s/../tailshare/tests/wsa_test.go.txt"}}' "$PWD" "$base" >"$base/tmp/tswinfixture.json"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go test -c -overlay="$base/tmp/tswinfixture.json" -modfile="$base/tmp/tswinfixture.mod" -mod=mod -ldflags="-s -w -checklinkname=0" -o "$base/tmp/tswinfixture.test.exe" ./tsnet >"$base/tmp/tswinfixture-build.log" 2>&1 || { tail -12 "$base/tmp/tswinfixture-build.log"; exit 1; }
echo "$base/tmp/tswinfixture.test.exe"
