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

## Upgrading existing profiles

Run just the storage checks from this directory with
`INTEROP_RACE=1 go test -race -v -count=1 -run '^TestProfileUpgrade$' .`.
The compatibility workflow runs both suites.

[The upgrade harness](upgrade_test.go) builds fresh binaries from both
release tags, the pre-versioned SDK at
`de985b1eecc570c570f1f7860aa9db232210bc71` and the working tree. Each
[child process](testdata/upgrade.go) owns two loopback engines. It exits
before the next binary opens the profile. Tests use disposable certificates
and files of 9 MiB + 12,345 bytes.

- A v0.3.6 sender prehashes. The new sender uses the same mode for this
  resume. The v0.3.7 pair uses Fast Send. Both leave a verified contiguous
  prefix. Changing the mode may require a fresh transfer.
- The release tags predate Partial v2, durable receipts and the SDK outbox.
  For those formats the historical producer is de985b1. Exercise both
  4 MiB blocks and an Eco transfer paused with 1 MiB blocks. With
  AdaptiveBlocks enabled after restart, the smaller size is retained.
  Without it, a complete group of four such blocks can be verified again
  as one 4 MiB candidate.
- The first process cancels from the transport at 4.5 MiB including
  overhead. A single upload lane leaves 4 MiB verified. Each new pair
  requires fresh consent. The coordinator compares the received SHA-256
  with the source, checks the resumed wire count against the remaining
  length with 512 KiB allowance, and rejects leftover partials.
- Separately the historical process exits from the first received callback
  after receipt publication and before the finish reply. One uncertain
  job and one pending job must survive. With the journal temporarily
  absent, the new binary must leave the index untouched. Restoring it
  allows reconciliation without a second offer. This mutation writes
  index version 1. The pending job uses its snapshot after source deletion.
  The coordinator verifies both delivered hashes and snapshot removal.

These tests cover local process replacement. They cannot establish
durability after power loss, platform-specific installer rollback or
compatibility with arbitrary private development snapshots.
