#!/bin/sh
# Linux loopback test. Does not require a FUSE mount or a real Tailscale profile.
set -eu
cd "$(dirname "$0")/.."
overlay=$(mktemp)
trap 'rm -f "$overlay"' EXIT
python3 - "$overlay" <<'PY'
import json
from pathlib import Path
import sys
root = Path.cwd()
files = {
    str(root/'desktop/fuse_cross_linux_test.go'): str(root/'fuse/dav_linux.go'),
    str(root/'desktop/cross_linux_test.go'): str(root/'tests/fuse-cross.go.txt'),
}
Path(sys.argv[1]).write_text(json.dumps({'Replace': files}))
PY
go -C desktop test -overlay="$overlay" -race -count=1 -run '^TestFuseCross$' .
