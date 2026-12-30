# SDK compatibility and diagnostics

Candidate additions after beta.1 include [Drive writes](drive-write.md). ErrorCode maps ErrDriveConflict to conflict, ErrDriveUnsupported to unsupported and ErrDriveUncertain to uncertain. Never automatically retry an uncertain commit.

This is the compatibility target for 1.0.0-beta.1. No stable tag has been issued.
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
| Partial and CAS | Partial v2 keeps saved geometry when negotiated. A sender using only 4 MiB blocks can reuse complete coarser groups after verification. CAS v1 has an independent private namespace and explicit cleanup. |
| [Extensions](../extensions/README.md) | ACL document v1 requires explicit default deny. Access is specific to the principal, operation, version and permission. Registration and grants belong to one profile. |
| [MCP](../mcp/README.md) | Optional local agent channel with separate credentials. Discover tools and their versioned names for the current agent. Do not retry actions automatically after cancellation or disconnection. |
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

### Error and delivery handling

These tokens apply to Go `tailshare.ErrorCode`. IPC, C and MCP each have
their own response envelopes. An error code alone cannot establish
whether a recipient committed a file.

| Code | Recommended host behavior |
| --- | --- |
| `ok` | Check the result too. An empty Job means no work was claimed. A negative delivery query leaves the previous outcome uncertain. |
| `cancelled`, `timeout`, `closed` | Stop waiting or scheduling. Restore state after restart and check any uncertain job before considering a new send. |
| `busy`, `network`, `disconnected` | Back off on transient pre-offer failures. Let the outbox manage its own schedule. Reconcile a possible lost acknowledgement. |
| `untrusted`, `rejected`, `permission` | Stop. Review trust, consent, ACL and OS permissions. |
| `expired`, `offer` | Refresh the list of pending offers. Do not apply a stale decision to another request. |
| `file`, `not_found`, `no_space`, `link` | Inspect the local resource or input. Preserve paused data until explicit discard. |
| `protocol`, `unknown`, unrecognized tokens | Keep state and surface the error. Probe capabilities only when permitted. |

### Tested upgrade paths

The [interoperability suite](../experiments/interop/README.md) exercises
single-file transfers in both directions with v0.3.6 and v0.3.7. For a
legacy contiguous partial preserve the same send mode. Use prehash for
v0.3.6, and the original Fast Send mode for the tested v0.3.7 profile.
Keep the source name, size and modification time stable for Fast Send.
A new offer still needs consent and the final digest must match.

The tests use development revision de985b1 for Partial v2, an unversioned
outbox and durable receipts. The release tags above predate those APIs.
Upgrades preserve the exact private directories and certificate pairs.
Older binaries opening a version 1 index are outside this contract.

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
