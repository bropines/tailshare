# Optional content-addressed cache

TailShare Drive already uses normalized FastCDC-style Gear boundaries. The
first possible cut is at 256 KiB. The mask changes at 1 MiB and the maximum
extent size is 4 MiB. SHA-256 identifies both the extents and their encoded
manifest. The optional local store lets multiple revisions reuse matching
extents even after insertions shift their offsets. Existing Drive IDs and
the network protocol stay unchanged.

## Usage

Use a private cache root and an immutable profile identifier. A scope covers
the profile ID, the local certificate, one peer ID and that peer's pinned
certificate. Create a fresh handle after changing profiles or pins. Use only a
trusted snapshot ID obtained through your application's consent flow.

```go
store, err := engine.OpenCAS(cacheRoot, profileID, peer, 512<<20)
if err != nil { return err }
defer store.Close()

// Optional local preparation, using an explicitly selected previous version.
if _, err := store.Prime(ctx, previous); err != nil { return err }

remote, err := engine.OpenDrive(ctx, trustedSnapshotID, peer)
if err != nil { return err }
reader, err := remote.SmartReaderWithCAS(ctx, tailshare.CacheConfig{
    RAMBytes: 8 << 20, Prefetch: true,
}, store)
if err != nil { return err }
defer reader.Close()
reusedBytes, err := reader.Fetch(ctx, stagingWriter, nil)
if err != nil { return err }
log.Printf("reused %d bytes", reusedBytes)
```

Publish staging data only after Fetch succeeds. The existing per-reader
disk tier and offline pinning use the separate SmartReader API. Use a single
peer, leave Dir empty and DiskBytes zero for SmartReaderWithCAS. Reads check
authorization, hash cached objects and fetch a missing or damaged extent
from that peer. Reads, basis hits during Fetch, and prefetch populate the
store. Prime and successful Fetch also store a manifest. Cache writes during
online reads are best effort. Inspect Stats for misses and write failures.

## Export and reuse

Prime returns a Drive snapshot ID. Export also accepts a trusted Drive ID
after Fetch. Export performs a local whole-file SHA-256 check before returning
a rewound temporary file in an existing private staging directory. A missing
manifest or block fails locally. No network request is made. A host may pass
that file into SendSnapshot, AcceptWithBasis or its own sync operation.
Keep a basis handle open until the inbound transfer reaches a terminal event.
Offer a basis only to a peer allowed to know which offered blocks matched.

```go
f, err := store.Export(ctx, trustedSnapshotID, privateStagingDir)
if err != nil { return err }
defer os.Remove(f.Name())
defer f.Close()
_, err = outbox.Enqueue(ctx, peer, f, "report.pdf", time.Time{}, 1)
return err
```

Enqueue makes its own private copy. Clearing this cache after admission
preserves the job. The staging file and the outbox need separate free space.
A normal transfer still requires the receiver's authorization and consent.

## Limits and privacy

- Keep roots separate from published drives, the inbox and other application
  data. Use one process per directory. The store holds plaintext. Unix
  subdirectories use mode 0700. On Windows protect the root with user ACLs.
- Each scope has a separate byte limit. The limit includes manifests and
  payloads. Filesystem overhead, memory and exported copies are separate.
  The store holds at most 262145 objects. Disk usage is rebuilt at open.
  Least-recently-used ordering is in memory only. Eviction can remove any
  object, including an earlier block of the current file.
- There is no remote cache lookup API. A peer can infer cache hits from
  which blocks a reader requests. Only prime data that may be compared
  with that peer. Select each basis explicitly. Do not pass an arbitrary
  remote ID to Export or forward the result without a user decision.
- Close attached readers before Verify, Clear and Close. Verify checks each
  object's checksum and discards corrupt objects. Clear removes the whole
  scope, including manifests. Reader.Clear drops its RAM tier only. Closing
  a store leaves data on disk. Revocation prevents further reads through the
  old handle. Call Clear on that handle before closing to erase its contents.
- Prime can leave verified objects behind after interruption. Prime and
  Export use the engine's shared hash and Drive in-flight budget when
  configured. The manifest and the in-memory file index have separate costs.

Run `go test -race -run '^TestCAS' ./internal/core` for transfer, quota,
isolation, corruption, symlink, concurrent access and queue integration tests.
