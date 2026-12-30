# TailShare relay (experimental)

An optional Linux CLI for delivering a file when the recipient is offline.
The server runs separately. The [desktop tools](../docs/relay.md) and Linux CLI
share the Go client in this module. There is no automatic
fallback, discovery, inbox polling, resume or automatic opening. Run one
instance per recipient and trust group. This service is intended for a private
network with a firewall and a dedicated unprivileged user.

## Build and test

From this directory on Linux with Go 1.27.5, run

```sh
go mod verify
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -o tailshare-relay .
```

Install the binary on the server and hosts using the CLI. Run the following in private working
directories outside source control. Use a local filesystem supporting flock
and hard links. Keep tokens, keys and output files outside the spool.

## Configure the server

Provide a TLS certificate chain for the server DNS name and its private key
(regular file, mode 0600, no symlink at the final path component). Restrict access to a private interface, for example a Tailscale
address. The default listener is HTTPS on 127.0.0.1:8443. Replace the example
address with your own.

```sh
umask 077
tailshare-relay token -file deposit.token
tailshare-relay token -file download.token
tailshare-relay serve -listen 100.64.0.10:8443 -dir spool \
  -cert chain.pem -key tls.key -deposit deposit.token -download download.token \
  -ttl 24h -quota 1073741824
```

Deliver only deposit.token to senders and only download.token to the recipient
through a separate confidential, authenticated channel. Each file contains
32 random bytes in lowercase hex. Keep the files private (0600). Rotate a
compromised token by generating a new file, restarting the service with that
file and provisioning the affected clients again. Restart after TLS renewal.
Use the system trust store for the server CA. The client refuses HTTP,
URL credentials, queries and redirects. Tokens travel in Authorization headers.
Keep headers and object IDs out of logs, including proxy logs.

## Send and accept

1. On the recipient host run `tailshare-relay keygen -file recipient.key`.
   Keep the secret key local and backed up. Give the printed public key to
   the sender over an authenticated channel. Verify the whole key before use.
2. On the sender host replace the public key and DNS name below. Use a stable
   input file. The CLI streams a binary age X25519 message to the server.
   Only the file contents are included. The server receives no original name.

```sh
tailshare-relay send -url https://relay.example:8443 -token deposit.token \
  -recipient 'age1...' -file photo.jpg
```

3. Send the printed 32-character ID separately to the recipient. A receipt
   indicates storage only. Confirm the sender, intended content and expected
   digest independently. To accept, the recipient explicitly chooses an ID,
   maximum plaintext size in bytes and a new destination in a private directory.

```sh
tailshare-relay receive -url https://relay.example:8443 -token download.token \
  -identity recipient.key -id 0123456789abcdef0123456789abcdef \
  -file received.bin -max 16777216
```

The client writes a 0600 temporary file and links it at the chosen path only
after age successfully authenticates the complete stream. An existing path
causes failure. Check the digest from the authenticated channel before using
the file. A process crash may leave hidden .tailshare-* plaintext files in
the output directory. Review and remove those manually.

## Limits and trust

- **age authenticates message integrity but does not identify a sender.**
  Anyone with the public key can construct a valid replacement. The relay
  can substitute entire messages, replay, delete or withhold them. IDs carry
  no signature. A compromised recipient key can expose stored messages.
- A server or terminating proxy sees IP addresses, object IDs, timing,
  approximate size and tokens. A deposit credential permits arbitrary opaque
  uploads and can exhaust quota. The server cannot enforce client encryption.
  A download credential grants read access to any known ID in this spool.
  There is no per-sender revocation, bandwidth control or built-in rate limit.
- POST /objects returns 201 and a random ID. GET /objects/{id} returns 200
  and ciphertext. Reads may repeat until expiry. The server uses one HTTP/1.1
  request per TLS connection. It caps connections at 32 total, 20 awaiting
  authentication and four per source IP. Users behind the same NAT or proxy
  share that IP allowance. Keep the network firewall in place.
- Up to four deposits and eight downloads can run concurrently (503 when
  busy). The 4096-object limit counts active deposits. The default 1 GiB
  quota covers ciphertext including age overhead and charges in-flight
  bytes before each write (413 on overflow). Concurrent deposits can run
  out of space mid-transfer. Allow extra disk space for filesystem overhead.
  Transfers have a 30-minute limit. Every 32 KiB of progress renews a
  30-second network deadline. Retrying a deposit creates another object.
- TTL applies to the last file modification time and defaults to 24 hours.
  Changing TTL also affects existing files. New reads stop at expiry. Active
  downloads may finish. Cleanup runs at startup, before deposits and once
  per minute, including during uploads. The server removes interrupted
  uploads, including leftovers at restart. Expiry cannot erase backups,
  copies or storage controlled by a hostile operator.

## Distribution

The relay is an AGPL-3.0-only application. Include [NOTICE](NOTICE), the
[license](../LICENSES/AGPL-3.0-only.txt) and matching source with distributions.
Follow the [project licensing guide](../LICENSING.md) for network source
offers. Keep deployment credentials and spool contents private.
