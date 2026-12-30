#!/bin/sh
# Use a complete clone. Override the baseline only for local comparisons.
set -eu
cd "$(dirname "$0")/../.."
baseline=${1:-de985b1eecc570c570f1f7860aa9db232210bc71}
rev=$(git rev-parse --verify --end-of-options "$baseline^{commit}")
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
mkdir "$work/old"
git archive --output="$work/base.tar" "$rev"
tar -xf "$work/base.tar" -C "$work/old"
export GOROOT="$(go env GOROOT)"
export GOTOOLCHAIN=local
export PATH="$GOROOT/bin:$PATH"
GOBIN="$work" go install golang.org/x/exp/cmd/apidiff@v0.0.0-20260908205506-85c1c2202aba
for module in . transport/local transport/quic; do
    (cd "$work/old/$module" && "$work/apidiff" -m -w "$work/api" .)
    (cd "$module" && "$work/apidiff" -m -incompatible "$work/api" .) > "$work/issues"
    if test -s "$work/issues"; then cat "$work/issues"; exit 1; fi
done
# Root exports aliases to core, so inspect their method sets directly too.
(cd "$work/old" && "$work/apidiff" -allow-internal -w "$work/core" ./internal/core)
"$work/apidiff" -allow-internal -incompatible "$work/core" ./internal/core > "$work/issues"
if test -s "$work/issues"; then cat "$work/issues"; exit 1; fi
