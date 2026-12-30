#!/bin/sh
# Use a private, loopback-only network namespace and a disposable profile.
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -race -o "$tmp/adapter" ./adapter
go test -race -c -o "$tmp/discover.test" github.com/bropines/tailshare/transport/localsend
cd "$tmp"
archive=LocalSend-CLI-1.19.1-linux-x86-64-musl.tar.gz
if [ -n "${LOCALSEND_ARCHIVE:-}" ]; then
 cp "$LOCALSEND_ARCHIVE" cli.tar.gz
else
 curl -fsSL "https://github.com/localsend/localsend/releases/download/v1.19.1/$archive" -o cli.tar.gz
fi
echo '62a1d957737e3fbaad5dfdff9d8c527f09e05c1164a185cdaa61b8c2602ededa  cli.tar.gz' | sha256sum -c -
tar xf cli.tar.gz localsend-cli
env -i HOME="$PWD" XDG_CONFIG_HOME="$PWD/config" XDG_DATA_HOME="$PWD/data" PATH=/usr/bin:/bin unshare -Urn sh -s <<'CHECK'
set -eu
ip link set lo up multicast on
ip route add 224.0.0.0/24 dev lo
LOCALSEND_ISOLATED=1 ./discover.test -test.run=^TestIsolatedMulticast$ -test.v
ip route del 224.0.0.0/24 dev lo
ip link set lo multicast off
printf 'TailShare LocalSend v2 file\n' >source.bin
mkdir -p received
(while :; do sleep .3;printf y;done) | timeout 10 script -q -c "stty cols 120 rows 40; ./localsend-cli --alias Target --destination received" /dev/null >receiver.log 2>&1 &
pid=$!
for i in $(seq 1 40);do grep -q "Ready to accept requests" receiver.log && break; sleep .1;done
openssl x509 -in config/localsend-cli/identity.pem -outform DER -out leaf.der
pin=$(sha256sum leaf.der|cut -d" " -f1)
./adapter -pin "$pin" -mode send
wait "$pid" || test "$?" -eq 124
grep -F "Message received" receiver.log
grep -F "https://example.org/tailshare-v2-test" receiver.log
cmp source.bin received/fixture.bin
./adapter -mode receive -pin "$pin" &
pid=$!
sleep .3
timeout 12 ./localsend-cli --alias Sender --port 53318 send --to 127.0.0.1 --text https://example.org/tailshare-v2-test
timeout 12 ./localsend-cli --alias Sender --port 53318 send --to 127.0.0.1 received/fixture.bin
wait "$pid"
CHECK
