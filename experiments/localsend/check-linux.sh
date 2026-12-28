#!/bin/sh
# The official binary is executed only inside a fresh network namespace.
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/probe" .
cd "$tmp"
archive=LocalSend-CLI-1.19.1-linux-x86-64-musl.tar.gz
curl -fsSL "https://github.com/localsend/localsend/releases/download/v1.19.1/$archive" -o cli.tar.gz
echo '62a1d957737e3fbaad5dfdff9d8c527f09e05c1164a185cdaa61b8c2602ededa  cli.tar.gz' | sha256sum -c -
tar xf cli.tar.gz localsend-cli
env -i HOME="$PWD" XDG_CONFIG_HOME="$PWD/config" XDG_DATA_HOME="$PWD/data" PATH=/usr/bin:/bin unshare -Urn sh -ec '
 ip link set lo up
 sleep 6 | timeout 6 script -q -c "stty cols 120 rows 40; ./localsend-cli --alias Target --destination ." /dev/null >receiver.log 2>&1 &
 pid=$!
 for i in $(seq 1 40); do
  if grep -q "Ready to accept requests" receiver.log; then break; fi
  sleep .1
 done
 openssl x509 -in config/localsend-cli/identity.pem -outform DER -out leaf.der
 pin=$(sha256sum leaf.der | cut -d" " -f1)
 ./probe -pin "$pin"
 wait "$pid" || test "$?" -eq 124
 grep -F "Message received" receiver.log
 grep -F "https://example.org/tailshare-v2-test" receiver.log
 ./probe -mode receive -pin "$pin" &
 pid=$!
 sleep .3
 timeout 12 ./localsend-cli --alias Sender --port 53318 send --to 127.0.0.1 --text https://example.org/tailshare-v2-test
 wait "$pid"
'
