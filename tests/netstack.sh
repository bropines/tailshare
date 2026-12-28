#!/bin/sh
# Use a Go overlay to leave the adjacent TailSocks core checkout untouched.
set -eu
cd "$(dirname "$0")"
source_file="$PWD/netstack_test.go.txt"
cd "${TAILSOCKS_CORE:-../../tailsocks/appctr/tailscale_src}"
overlay=$(mktemp)
trap 'rm -f "$overlay"' EXIT
python3 - "$source_file" >"$overlay" <<'PY'
import json, os, sys
print(json.dumps({"Replace": {os.path.abspath("wgengine/netstack/tailshare_p0_test.go"): sys.argv[1]}}))
PY
go test -overlay="$overlay" -ldflags=-checklinkname=0 -count=3 -run '^(TestTailShareUserspaceForward|TestTailShareUDPIngress|TestGuardLoopbackAcceptTCP|TestProcessLocalTCPPortForwards)$' -timeout 2m ./wgengine/netstack/
