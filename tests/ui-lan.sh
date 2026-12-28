#!/bin/sh
# Two real desktop processes, no packets on host interfaces.
set -eu
cd "$(dirname "$0")/.."
exec unshare -Urn sh -eu -c '
 ip link set lo up
 ip link add test0 type dummy
 ip link set test0 up
 for ip in 1 2; do ip addr add 192.168.201.$ip/24 brd + dev test0; done
 exec timeout 45 python3 tests/ui-lan.py
'
