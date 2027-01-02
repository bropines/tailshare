#!/bin/sh
# SPDX-License-Identifier: BSD-3-Clause
set -eu
cd "$(dirname "$0")"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go test -c -race -tags ts_omit_logtail -o "$work/nodes.test" .
unshare -Urn sh -ec 'ip link set lo up; export TAILSHARE_TSNET_ISOLATED=1; exec "$1" -test.v -test.timeout=2m' isolated "$work/nodes.test"
