# Preparing folders and mixed batches

Set `Config.BatchHashWorkers` on the sender to enable local preparation
progress for SendBatch, SendSelectableBatch and batches with inline parts.
The wire format stays compatible with existing receivers. One batch still
requires one offer decision and a complete manifest with per-file SHA-256
before the offer. A selected subset is authorized against the original offer.

| Value | Behavior |
| --- | --- |
| 0 | Default serial hashing, no new events |
| 1 | Serial with preparation progress |
| 2 to 4 | Bounded parallel hashing with preparation progress |

The limit applies per batch. MaxStreams and the initial shared hash budget
can lower it. LowPower selects one worker. A shared ResourceBudget also
regulates ongoing hash work across batches and engines. Start with one
worker on battery or rotating media. Benchmark the actual storage device
before increasing concurrency.

For values above one, **Item.Open must be safe for concurrent calls** during
preparation. Even a single preparation worker does not serialize later
network uploads. Each call must return a fresh SDK-owned file descriptor.
An opener that blocks cannot be forcibly interrupted by context cancellation.
A failed worker cancels its peers. Send waits for them to exit before returning.

With a nonzero worker count, outgoing `hashing` events of kind `batch` carry
the tag from WithTag and the operation ID used by later upload events.
Count is the number of source files. Total and Done are local bytes read.
Directories and inline parts are excluded. There are no preparation events
for batches containing no source files. Intermediate updates are throttled to
one every 200 ms. Diagnostics.Prepare, when enabled, is elapsed wall time
since preparation began. Transfer progress has independent counters and may
cover only the subset accepted by the receiver.

Files of up to one 4 MiB block can reuse their manifest digest for a fresh PUT,
including when BatchHashWorkers is zero.
The sender checks the open file identity and metadata, and still rereads
resume candidates. The receiver verifies each transmitted block, followed
by a full SHA-256 readback. A changed source can fail the transfer.

## Reproduce the local benchmark

```sh
go test ./internal/core -run '^$' -bench '^BenchmarkBatchPreparation' -benchtime=4x -count=3
```

This benchmark times preparation of 32 files of 4 MiB each after discovery.
It excludes offer negotiation, payload transfer and final readback. In one
Linux run on a Core i5-14400F with tmpfs, median preparation times were
85.0 ms with serial defaults, 45.5 ms with two workers and 22.8 ms with
four. Cold storage and thermal constraints can change the result.
