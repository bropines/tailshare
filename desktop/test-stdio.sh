#!/bin/sh
# Real subprocesses and authenticated sockets in a private Linux namespace.
set -eu
cd "$(dirname "$0")"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go build -o "$work/tailshare" .
unshare -Urn sh -eu -c '
 ip link set lo up
 ip link add test0 type dummy
 ip link set test0 up
 for n in 1 2; do ip addr add 192.168.201.$n/24 brd + dev test0; done
 exec timeout 60 python3 test-stdio.py "$1"
' -- "$work"
