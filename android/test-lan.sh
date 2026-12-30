#!/bin/sh
set -eu
cd "$(dirname "$0")"
mkdir -p build
go -C bridge test -race -c -o ../build/bridge.test .
exec unshare -Urn sh -eu -c '
 ip link set lo up
 ip link add test0 type dummy
 ip link set test0 up
 for host in 1 2; do ip addr add 192.168.204.$host/24 brd + dev test0; done
 export TAILSHARE_ANDROID_LAB=1
 exec timeout 45 ./build/bridge.test -test.v
'
