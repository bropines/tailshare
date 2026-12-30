# SDK and local service validation

Local development snapshot on feat/one. These checks cover isolated fixtures. They do not measure a phone battery, a production tailnet or a macOS application.

## Recovery

The source contained 10,737,430,585 bytes, with SHA-256 `32769de27d5cddb57d12d36de6693ff156b7106e72e4eb744cc89aec6b1cf9fa`. The test cancelled after crossing 4 GiB, recreated both engines, requested consent again and independently hashed the received file. Both runs matched. Sender wire counts include protocol overhead. Exact cancellation offsets depend on scheduling.

| Linux loopback configuration | Bytes retained | Second pass wire bytes |
| --- | ---: | ---: |
| Standard 4 MiB blocks | 4,324,327,424 | 6,427,356,453 |
| 8 MiB shared payload budget, one hash worker, Eco → Performance | 4,327,473,152 | 6,441,106,101 |

The second case retained the negotiated 1 MiB unit after restart. Allow 22 GiB free scratch space. Run each command separately from the project root.

```sh
TAILSHARE_TEST_10G=1 go test -count=1 -v ./tests -run TestPowerCycle
TAILSHARE_TEST_BUDGET=1 TAILSHARE_TEST_10G=1 go test -count=1 -v ./tests -run TestPowerCycle
go test -race ./internal/core -run 'Receipt|Outbox|Selection|Basis|PreviewAndRepair|Resource|Thermal|AdaptiveBlock'
go test -race ./transport/routes
```

The two-path transfer used two loopback TCP listeners merged into one receiver. A TCP reset and failure of one listener during an upload left a working route and a matching final SHA. A pin change during reuse stopped a separate transfer. The [compatibility harness](../experiments/interop/README.md) ran 20 combinations with separate processes for the current SDK, v0.3.6 and v0.3.7, including a run with the race detector. No cross-version claim is implied for new optional operations.

## Local IPC

[Local daemon test](../experiments/daemon/README.md) passed on Linux with a Unix socket and on Windows with a named pipe. It covers distinct client processes, an unknown identity, controller exclusion, release and revocation. The [C client](c-abi.md) queried storage via the Linux amd64 shared library and Windows amd64 DLL. macOS arm64 was cross-compiled only. No application was installed to perform the checks.

```sh
go test -race ./daemon ./ipc
go -C transport/local test -race ./...
go -C experiments/daemon test -race ./...
go -C bindings/c test -race ./...
TAILSHARE_SOAK=35s go test -count=1 -v ./daemon -run TestDaemonSoak
```

One short in-process stress run established 50,711 authenticated sessions over net.Pipe in 35 seconds. At both sample points it had 4 goroutines and 7 open descriptors. Go live heap after forced garbage collection went from 406,568 to 562,896 bytes. This is a regression check for runaway retention, not a process RSS budget. The optional long run uses a slower cadence. For example, set TAILSHARE_SOAK=24h and pass -timeout=25h. Long-duration stability remains to be verified.

## Release checks still needed

- Confirm the complete day-long run and inspect memory, CPU time and handles under real user workloads.
- Validate on hardware with LAN, direct Tailscale, relayed paths and QUIC. Record first-byte latency, final verification time, CPU seconds/GiB, thermal state, power and p95 interactive latency under load.
- Exercise the native macOS endpoint, filesystem-specific crash recovery and disk exhaustion on supported operating systems.
- Before a stable tag, freeze public API and error semantics and review client integration, provisioning and independent security testing.

## SDK 1.0 development checks

These local results describe the feat/sdk-one worktree. Keep the environment
and the version under test with each result. In particular the 100 GiB run
used the b4d45d8 core in a separate source tree, with the larger test fixture.
The 10 GiB regression ran against the updated worktree. Both used the shared
8 MiB buffer budget, a loopback TCP path, explicit consent after restart and
a separate SHA-256 readback. The second pass includes protocol overhead.

| Source bytes | Retained bytes after interruption | Second pass wire bytes | SHA-256 |
| ---: | ---: | ---: | --- |
| 107374194745 | 43003150336 | 64695067247 | `6c51ad72576a7aadb3a39235e30a69fd09c86cb0fbcd1d69f7da946ecf4b8bae` |
| 10737430585 | 4357881856 | 6411860653 | `32769de27d5cddb57d12d36de6693ff156b7106e72e4eb744cc89aec6b1cf9fa` |

For the large test set TMPDIR to a private scratch filesystem with at least
210 GiB available. The small-file test needs 2 GiB and 210k inodes.

```sh
TAILSHARE_TEST_BUDGET=1 TAILSHARE_TEST_100G=1 go test -timeout 65m -count=1 -v ./tests -run TestPowerCycle
TAILSHARE_TEST_100K=1 go test -timeout 45m -count=1 -v ./tests -run TestBulk100K
go test -race -count=1 ./internal/core -run 'PartialProcessCrash|DriveExportENOSPC|CAS'
```

- The RAM-backed small-file run verified 100,000 distinct 1 KiB files over
  loopback mTLS in 25 batches with 25 decisions. The test took 8.92 seconds.
- The process crash test exits a helper without deferred cleanup during the
  second block. A new process reuses the first verified 4 MiB after consent.
  Linux also exercises export to /dev/full and a subsequent cache retry.
- The Windows route test now checks for a new secondary request after the
  stalled write was released. A simulated 3.2 second post-verification delay
  reproduced the previous timeout even after successful failover. The revised
  test passed that scenario and 20 native Windows repetitions. This does not
  identify the exact delay on the hosted runner.
- The embedded ABI smoke test ran on Linux and Windows x64. Python, Rust and
  .NET exchanged data on Linux. Swift and Kotlin/JNI exercised open, status
  and close on Linux. The TypeScript client used a real local daemon over
  authenticated IPC. Mobile application integration remains a separate check.
- Twenty interoperability cases passed under the race detector. The Go API
  check passed against de985b1. Optional operations still require discovery.

A 60-second run of TestDaemonSoak on the updated development tree completed
73,451 local authenticated sessions. Goroutines stayed at 5, open descriptors
at 8, and live Go heap after GC changed from 847,016 to 1,117,048 bytes.
The short test uses an in-memory pipe. It does not validate day-long stability
or the resident memory of a platform client.

## Beta profile migration

The [profile upgrade tests](../experiments/interop/upgrade_test.go) ran
on Linux amd64 under WSL using private directories, mTLS and local TCP.
For each 9,449,529-byte source the historical process retained 4,194,304
bytes and the upgraded receiver obtained fresh consent. Each final SHA-256
matched. The counts below include sender-side protocol overhead from one
run. The two de985b1 Eco cases start from 1 MiB checkpoints.

| Historical producer and mode | Resume block | Resumed wire bytes |
| --- | ---: | ---: |
| v0.3.6 prehash | 4 MiB | 5,271,438 |
| v0.3.7 Fast Send | 4 MiB | 5,271,507 |
| de985b1 Partial v2 | 4 MiB | 5,273,698 |
| de985b1 Eco, adaptive on restart | 1 MiB | 5,289,675 |
| de985b1 Eco, default on restart | 4 MiB | 5,273,698 |

A separate de985b1 process stopped inside its received callback before
acknowledging the first of two jobs. The new SDK preserved both jobs and
the original index when the journal was unavailable. Reconciliation with
the restored journal confirmed the first delivery without another offer.
It wrote queue version 1, delivered the pending snapshot after source
deletion and reclaimed both snapshots. The test verifies two file hashes
and an empty queue. It exercises process interruption on a live filesystem.
