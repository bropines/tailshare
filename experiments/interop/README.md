# SDK wire interoperability

Run from this directory in a Git checkout with the two release tags already
available. No repository files are changed. This does not fetch any sources.

```sh
go test -count=1 -v .
INTEROP_RACE=1 go test -race -count=1 -v .
```

The optional second command enables the Go race detector for the coordinator
and the actual SDK binaries. It needs a supported host toolchain with cgo.

The coordinator verifies the local tag revisions before extracting their Go
SDK files to temporary directories using git archive.

| Tag | Expected revision |
| --- | --- |
| v0.3.6 | 121c479d6dbe2738a4b96649cdb1a5f31fb1f568 |
| v0.3.7 | 7b5956fbbf1785a798f11a314d8ebba1bc038d06 |
| current | SDK files in the working tree |

Each binary uses the same [test host](testdata/main.go). The historical
SDKs use an empty configuration hook. Only the working-tree binary sets
AdaptiveBlocks and LowPower. Each transfer uses two independent processes,
fresh identities, pinned mutual TLS, and an ephemeral TCP port on 127.0.0.1.
Only a fixture offer from the pinned peer is accepted. No installed clients,
user profiles, Tailscale service or physical devices are involved.

The matrix tests both directions with each older peer and a current-to-current
control. Each pair runs four times with both options off, AdaptiveBlocks only,
LowPower only and both on. The coordinator computes SHA-256 independently for
the 16 MiB + 12,345 byte random source and each received file. It checks for a
single consent, a successful delivery acknowledgement, and expected outgoing
request counts on a clean loopback connection with no injected failures.

- Current to v0.3.6 needs an extra request for Fast Send fallback, then one
  hashing event. A v0.3.6 sender itself prehashes without emitting this event.
- v0.3.7 supports Fast Send. Both historical releases keep 4 MiB blocks.
- A current sender also reports the effective block size in its progress
  event. In the control pair, both options together select 1 MiB blocks.
- For historical senders the check of block geometry uses request counts.
  The test does not decode TLS traffic or inject network loss. It covers
  ordinary single-file delivery, excluding queued delivery, Drive and batches.
