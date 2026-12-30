# Shared file transfer resources

The Go SDK has an optional, in-process resource budget. An application can give
its LAN and Tailscale engines the same budget pointer. An omitted
`Config.Resources` preserves previous behavior. The zero value of
`ResourceBudget` is usable. Never copy a budget after first use.

```go
budget, err := tailshare.NewResourceBudget(tailshare.ResourceLimits{
    BufferBytes:    16 << 20,
    MaxHashWorkers: 2,
    DriveRAMBytes:  8 << 20,
    Profile:        tailshare.PowerAuto,
})
if err != nil {
    return err
}
lanConfig.Resources = budget
tailnetConfig.Resources = budget
// Construct both engines with their own identity, callbacks and policy.

// The host observes device state. No sensor API or polling loop is required.
if err := budget.SetThermal(tailshare.ThermalHot); err != nil {
    return err
}
defer budget.SetThermal(tailshare.ThermalNormal)
```

Use `SetProfile` for user preferences or the host's battery saver.
Use `SetThermal` for current temperature pressure. Calls are safe during a
transfer. Invalid values return an error and leave the previous policy in
place. The host should apply hysteresis before reporting a cooler state.

| Profile or hint | Concurrent chunk uploads across engines | Shared buffer ceiling | Shared file hash workers | Optional outgoing compression |
|---|---:|---:|---:|---|
| PowerAuto, normal | Adaptive up to 32 | Configured | Configured | If negotiated |
| PowerPerformance, normal | Adaptive up to 32 | Configured | Configured | If negotiated |
| PowerBalanced or ThermalWarm | 4 | 16 MiB | 2 | If negotiated |
| PowerEco or ThermalHot | 2 | 8 MiB | 1 | Off |
| ThermalCritical | 1 | 4 MiB | 1 | Off |

The lowest applicable limit wins. Auto and Performance currently share their
normal policy. Neither forces the adaptive window to grow or overrides the
host's explicit caps. Zero settings select 16 MiB and two workers. Explicit
`BufferBytes` must hold at least one 4 MiB block. The worker setting accepts
1–32. `Config.LowPower` continues to cap file and one-pass stream concurrency
on its engine and opt out of compression. Existing mobile fast-send caps apply.

## Scope and lifecycle

* `Stats()` snapshots the effective budget limits and current work. It excludes
  any lower per-engine caps. `BufferBytes` counts outstanding payload
  reservations. `IdleBytes` measures cleared, reusable buffers. The byte limit
  covers both. Power-of-two blocks from 256 KiB through 4 MiB go to a private pool. `Trim()` drops idle references
  immediately. A one-shot timer drops them after about ten seconds without
  another pooled block being returned. No polling or permanent worker is needed.
* The byte budget covers fast-file source blocks and retained outgoing
  compressed bodies. Compression never waits for space already occupied by its
  source. Saturation sends the original bytes. Smaller payloads are charged by
  actual length. Hash scratch buffers, TLS, deflate workspaces, kernel buffers,
  the Drive cache and Go runtime memory are separate. A 16 MiB setting does
  **not** cap process RSS at 16 MiB. Releasing memory to the OS depends on Go.
* File prehashing, fast-file digests and final file verification share hash
  worker slots. Long local hashing passes yield every 4 MiB. Inline network
  integrity checks, stream consumers and Drive operate independently.
* In-flight blocks can finish after a limit drops. The budget admits more work
  once outstanding reservations fit the new policy. Cancellation and engine
  shutdown interrupt queued work. A receiver advertises its stream limit and
  codec support at offer time. A subsequent change does not invalidate a
  previously negotiated body. For an active transfer, update the sending host's
  hint to reduce the bulk window and skip future compression attempts.
* The budget is local. It does not expose sensor readings or share device
  identity, file contents, ACLs or transfer metadata with another engine.

## Receiver feedback during a transfer

Enable this separately from diagnostics. Both endpoints must opt in. A sender
can request hints without providing its own budget.

```go
sendConfig.ReceiverFeedback = true
receiveConfig.ReceiverFeedback = true
receiveConfig.Resources = budget
// After acceptance the receiving host can call budget.SetThermal or SetProfile.
```

For chunked files and batches, the sender requests feedback with the
`TailShare-Feedback: 1` header on each PUT over the authenticated channel.
Only a receiver with a budget and feedback enabled replies, and only on a
successful `stored` ACK. The sole response value is `1/N`, where N is a
coarse budget ceiling (1, 2, 4 or 32). Peers can infer changes in available
capacity. The header carries no readings, profile, memory usage or reason.
Missing, repeated or unknown values are ignored. Older peers keep their
existing behavior without additional round trips or offer changes.

A lower hint drains the existing window, leaving already dispatched blocks
intact. Concurrent bulk sends to the same peer share the cap. Tiny batches
retain independent priority windows. At 1 or 2 the sender disables optional
encoding for newly dispatched blocks. As pressure eases, each window of fresh
positive ACKs can relax the ceiling by one lane. The sender can restore its
previous concurrency for compressed blocks too. Further growth uses ordinary
throughput probes. A late ACK from an older window cannot lift the ceiling.
The negotiated stream and codec limits, local resource limits and ordinary
rate controls still apply. For example, a transfer accepted with one stream
stays at one even if the device cools. This advisory mechanism does not
replace local admission, consent, quota or integrity checks. It is not a
global throttle across different senders.

## Drive and prefetch

Set `DriveRAMBytes` to a positive size to cap the total cached Drive payload
across the engines. Zero preserves per-reader behavior and disables global
accounting of cached extents. A reader still respects its own
`CacheConfig.RAMBytes` and never starts caching if its local limit is zero.
`RemoteDrive.CachedReader` keeps its two-extent cap and also participates.
Online readers inherit the engine budget. To include a verified offline pin,
use `budget.OpenPinnedDrive(ctx, id, cfg)`. The package-level function has no
budget and is unchanged. Always close a SmartReader when finished.

A global least-recently-used list controls eviction, with separate content
and authorization per reader. An extent larger than the cap can still be read,
but is not retained. Active read results, snapshot indexes and disk storage
are outside this retained-byte limit. Inspect `Stats().DriveRAMBytes` and
`Stats().DriveRAMLimit` for current usage and effective ceiling.
`Trim()` evicts all shared Drive RAM entries. It does not remove on-disk
pins or other files.

Eco and Hot cap the shared Drive cache at 4 MiB. Critical drops cached extents
and suspends retention. Warm or higher, Eco and static LowPower suppress new
speculative prefetch. Explicit user reads remain available. Thermal changes
never alter the negotiated block geometry of an ongoing file transfer.

## Sparse zero blocks and compression

Both peers must enable compression. A zero block has no network body, and
its claimed SHA-256 must match the digest of exactly that many zero bytes.
On receiving such a block, TailShare replaces stale bytes in the target range,
including bytes left by an interrupted write. It extends the file only when
needed and never shrinks it during a block write. The remaining file SHA-256
check and logical quota reservations still apply.

Linux can release previously allocated extents through
[hole punching with KEEP_SIZE](https://man7.org/linux/man-pages/man2/fallocate.2.html).
On Windows the SDK requests
[FSCTL_SET_SPARSE](https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-fsctl_set_sparse)
and uses
[FSCTL_SET_ZERO_DATA](https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-fsctl_set_zero_data)
for existing ranges. If a filesystem does not support the operation, the SDK
explicitly writes zeros over existing bytes. Physical disk savings depend on
the filesystem. Ordinary files and raw transfers need no protocol changes.

Before spending a compression slot, blocks of 32 KiB and larger with a
repetitive header also get a 4 KiB interior sample. The samples only decide
whether to attempt deflate. The sender rewinds the source and still checks the
entire block. Compression requires at least one eighth savings.

## Validation

```sh
go test -race ./internal/core -run 'TestReceiverFeedback|TestResource|TestCodec|TestSparseZero|TestFast|TestBudgetDrive' -count=5
go test ./internal/core -run '^$' -bench 'BenchmarkResource|BenchmarkZeroBlock' -benchmem -count=5
```

The microbenchmarks measure local warm buffer reuse, SHA-256 over an in-memory
reader and repeated replacement of one zero range. They do not measure disk
durability, end-to-end network speed, battery life or device temperatures.

## Presets and memory pressure

Use `b, err := tailshare.PresetBudget("balanced")` and assign the same pointer
to Config.Resources on related engines. Existing custom limits and omitted
budgets remain supported.

| Preset | Fast buffers | Drive RAM | Drive reads in flight | Hash workers |
|---|---:|---:|---:|---:|
| minimal | 4 MiB | disabled | one extent up to 4 MiB | 1 |
| eco | 8 MiB | 4 MiB | 4 MiB | 1 |
| balanced | 16 MiB | 32 MiB | 16 MiB | 2 |
| performance | 128 MiB | 64 MiB | 64 MiB | 4 |

These independent caps exclude the Go runtime, TLS, socket buffers, manifests,
application memory and the local store index. In-flight and retained data
can overlap. Lowering a limit lets active blocks finish. The presets also
bound concurrent file opens during batch hashing. Hosts can use
AdmitBackground(ctx) to share those slots for maintenance. Always release
before calling a transfer API. Stats.OpenFiles counts these admissions only.

Call SetPressure(level, batterySaver) from OS notifications. MemoryLow and
MemoryCritical trim idle buffers and prevent retention of newly returned
buffers. Critical pressure also drops shared Drive RAM and limits dispatch
to one lane. Battery saver caps work at two lanes and one hash worker.
Use SetThermal independently. Recover in steps by reporting MemoryLow
after critical pressure and MemoryNormal after cooling. The engine does
no sensor polling and schedules no recovery timer.
