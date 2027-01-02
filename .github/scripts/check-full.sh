#!/bin/sh
# Build the release pair before attempting the optional isolated integration test.
set -eu
cd "$(dirname "$0")/../.."
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
export GOROOT="$(go env GOROOT)"
export GOTOOLCHAIN=local
export PATH="$GOROOT/bin:$PATH"
GOBIN="$work" go install golang.org/x/vuln/cmd/govulncheck@v1.11.0
"$work/govulncheck" -version
(cd transport/tsnet && "$work/govulncheck" -tags ts_omit_logtail ./...)
(cd bindings/c && "$work/govulncheck" ./... && "$work/govulncheck" -tags tailshare_quic ./...)
export TAILSHARE_TSNET_TEST_LIB="$work/libtailshare_engine.so"
export TAILSHARE_TSNET_TEST_CLI="$work/tailshare-tsnet"
go -C transport/tsnet build -trimpath -tags ts_omit_logtail -ldflags '-s -w' -o "$TAILSHARE_TSNET_TEST_CLI" ./cmd/tailshare-tsnet
python3 transport/tsnet/full.py --test "$TAILSHARE_TSNET_TEST_LIB"
"$work/govulncheck" -mode=binary "$TAILSHARE_TSNET_TEST_LIB"
"$work/govulncheck" -mode=binary "$TAILSHARE_TSNET_TEST_CLI"
python3 installer/package_full.py "$TAILSHARE_TSNET_TEST_LIB" "$TAILSHARE_TSNET_TEST_CLI" "$work/Full.zip"
if unshare -Urn true 2>/dev/null; then
    sh transport/tsnet/check-isolated.sh
else
    echo "::warning::Isolated tsnet requires an unprivileged user and network namespace. Run the isolated check on a compatible Linux host before release."
fi
