# SDK compatibility and diagnostics

This branch is a release candidate work area. No stable tag has been issued.
Clients should pin a revision and use named fields in Go struct literals.
Do not persist Go struct layout, pointers or raw error strings.

## Contracts

| Surface | Version and migration |
|---|---|
| Go API | The CI baseline is de985b1. The check compares Go exports, including methods on core aliases, and the optional local and QUIC modules. Review semantic changes separately. |
| [Wire](protocol.md) | Probe explicit capabilities. Missing headers mean legacy behavior. A capability never grants consent. |
| [IPC](ipc.md) | Envelope v1. Discover methods before use. After a new epoch or expired cursor rebuild the snapshot. Never replay a mutation on reconnect. |
| [Embedded](embedded.md) | Check ts_engine_version before opening. Use byte lengths and distinguish ABI return codes from operation results. |
| Outbox | An unversioned index is the legacy subset of format 1. Opening validates it without rewriting. The next atomic update writes Version 1. Unknown or repeated versions fail before cleanup. |
| Partial and CAS | Existing Partial v2 geometry stays attached to the original transfer. CAS v1 has an independent private namespace and explicit cleanup. |
| Receipts | Keep the inbox, peer identity, local certificate and journal together. Reconcile uncertain delivery before deciding whether to resend. |

Back up a stopped profile before an upgrade. Never run multiple processes
against the same private state. Keep the backup private. Restore all parts
together if rollback is required. A snapshot taken before an acknowledged
delivery can contain stale jobs. Check the recipient before replaying.

Use errors.Is in Go. Treat ErrorCode as a machine token and tolerate unknown
codes. A local cancellation or timeout can race successful remote delivery.
An uncertain result requires reconciliation or explicit user review. Stop on
trust, policy and permission failures. Never downgrade authentication to
recover from a failure. A busy result can be retried only when the operation
is known to be safe.

## Peer diagnostics

```sh
tailshare doctor --peer DEVICE --samples 5 --timeout 15s --archive report.zip
```

The CLI reuses the configured profile and pin. The Go equivalent is
Engine.Doctor(ctx, peer, samples). The call performs 1–10 sequential hello
requests without transferring user content. The JSON report includes
authenticated capabilities, local socket type, observed connection and TLS
cost, median and p95 hello durations in microseconds. A shared budget adds
resource counters. The optional new ZIP contains only doctor.json. Nothing
is uploaded and an existing path is never overwritten.

Dial time can include an outer transport handshake. The TLS field describes
the SDK handshake. A small sample p95 is usually the maximum. These timings
do not establish NIC throughput, direct versus relayed VPN routing, packet
loss, remote disk rate or thermal state. Use TransferDiagnostics on a real
transfer for local stage costs. Inspect the report before sharing because
capabilities, counters and timing can still characterize a device.

## Reproducible checks

```sh
sh .github/scripts/check-sdk.sh
INTEROP_RACE=1 go -C experiments/interop test -race -count=1 ./...
sh bindings/c/embedded/check.sh
```

Run from a full checkout with the baseline commit and release tags present.
The check uses a pinned apidiff tool built outside the SDK module. Update
the baseline only after reviewing intentional changes. See [validation](sdk-validation.md).
