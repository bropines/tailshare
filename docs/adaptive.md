# Adaptive uploads and timing snapshots

Chunked file uploads normally use 4 MiB blocks. Fast files with AdaptiveBlocks can negotiate a smaller unit. A resumed partial retains its saved geometry. The sender adapts the number of admitted blocks per peer. Jobs share the bulk window and a FIFO, while tiny-file jobs use separate windows and priority-aware engine slots. A reduced ceiling lets existing requests finish. It never abandons a partially written block.

The controller starts at up to four lanes. It measures aggregate payload service rate over a full window and rolls back probes without a material gain. It ignores resumed cache hits, tiny encoded payloads in bulk, busy replies, retries and paced samples. Time spent queueing, reading, hashing and encoding does not count as path delay. For a single ordered producer the measured read and hash rate also bounds useful growth. A queue-bound probe returns to the previous setting.

On a long-latency path a cold five-second stall can reduce the window. A sustained service time of two seconds or more allows a single-lane probe every five eligible windows, subject to the same throughput checks. This lets a slow connection recover. A busy peer is retried using the existing bounded backoff.

A shared [resource budget](resources.md) limits future dispatches on profile and temperature changes. For a fast file each lane must also fit a full payload buffer in the configured budget. The buffer allocator separately enforces the total across peers. Adaptive limits do not change the receiver's negotiated cap. A new offer is required to renegotiate a low cap advertised by the receiver.

## Opt-in diagnostics

```go
cfg.Diagnostics = true
cfg.Event = func(ev tailshare.Event) {
    if d := ev.Diagnostics; d != nil {
        // Copy values into a bounded host queue. Never block this callback.
        select {
        case snapshots <- *d:
        default:
        }
    }
}
```

Outgoing chunk progress carries a fresh snapshot. Other events have a nil pointer. Use the existing progress fields for logical speed, useful bytes, encoded payload, retries, ETA and window size. Keep completion separate from 100% progress. Verification and publication are still pending.

Durations use Go time.Duration (nanoseconds in JSON). Elapsed measures wall time during block dispatch. Other values accumulate per acknowledged block and overlap across workers. They must not be added to compute elapsed time. Subtract two snapshots for an interval view.

| Stage | What the sender observed |
| --- | --- |
| WindowWait | Dispatch waiting for an adaptive peer-window reservation. This overlaps work and excludes time spent at the job's own hard limit. |
| Queue | Admission to local buffer, hash and upload resources, including acquiring a buffer. |
| Read, Hash | Ordered fast-file source reads and SHA computation. Read also includes direct file reads during HTTP writes. |
| Prepare | Other worker preparation, including opening files and legacy block hash reads. |
| Encode, Copy | Codec work including input reads, and copying buffered source bytes. |
| Pacing, RetryCost | Intentional rate limiting, and elapsed time before the final attempt including retry delay. |
| Setup | Connection acquisition, TLS, local policy checks and request setup. |
| Write | HTTP writes, excluding timed input reads and pacing. |
| Response | Time between write completion and decoding the peer's reply. |

DominantStage returns the largest cumulative stage as a lower-case hint. Response includes network latency and peer work. A slow reply cannot identify the receiving disk's speed. Diagnostics contain no paths or file contents and do not change the protocol.

## Local measurements

```sh
go test -race ./internal/core -run 'Test(Adaptive|TransferDiagnostics|EcoRequest|SharedPath|Window|Observe|Upload)'
GOMAXPROCS=4 go test ./internal/core -run '^$' -bench '^BenchmarkAdaptiveIO$' -benchtime=64x -count=7 -benchmem
go test ./internal/core -run '^$' -bench '^BenchmarkAdaptiveDiagnostics$' -benchmem
```

On Linux amd64 with Go 1.23.6, warm source file, mTLS over net.Pipe, 4 MiB per PUT and discard on receive, median MB/s for 16, 32, 64, 128 and 256 KiB HTTP buffers were 1101, 1234, 1183, 1177 and 1367. A shorter five-run sample with 15 iterations gave 1016, 1117, 1112, 1182 and 1161. The larger sizes gave inconsistent gains. Eco and hot profiles use 32 KiB instead of the usual 64 KiB, saving 32 KiB per active unpaced bulk HTTP writer. Idle buffers can remain in separate Go pools. The controller and counter update microbenchmark allocated zero bytes per iteration. Event snapshots and the network stack have separate costs.

These are isolated copy and scheduling measurements. They exclude final verification, packet loss and real device power consumption.

When an older Fast Send client resumes a smaller-unit partial without negotiating block size, the receiver groups only complete sets of sub-blocks into 4 MiB candidates. A short final block needs all its existing sub-blocks. Missing groups are resent and corrupt groups fail the sender digest check before reuse.
