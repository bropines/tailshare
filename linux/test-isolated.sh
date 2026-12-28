#!/bin/sh
# Run only disposable instances. No host interfaces are added or changed.
set -eu
cd "$(dirname "$0")"
TAILSHARE_HOST_NETNS=$(readlink /proc/self/ns/net)
export TAILSHARE_HOST_NETNS
exec unshare -Urn sh -ec '
ip link set lo up
ip link add test0 type dummy
ip link set test0 up
ip address add 192.168.11.1/24 dev test0
ip address add 192.168.11.2/24 dev test0
exec "$@" /usr/bin/python3 -B integration.py
' test "$@"
