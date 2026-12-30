# TailShare Drive developer preview

Drive exposes a single immutable file snapshot to a named list of already pinned devices. Only an explicit publisher binds the Tailscale port. Stop any other receiver on that profile first. A normal TailShare receiver serves no Drive content. Use a private test file for the preview.

```sh
# Publisher, for one hour
tailshare drive serve --peers READER_ID --ttl 1h ./movie.mp4
# Reader, using the trusted id printed by the publisher
tailshare drive get --peers PUBLISHER_ID SNAPSHOT ./new.mp4
tailshare drive get --peers A,B --basis ./old.mp4 SNAPSHOT ./updated.mp4
tailshare drive cat --peers A --offset 4096 --length 8192 SNAPSHOT > part.bin
tailshare drive mount --peers A,B --ttl 30m SNAPSHOT
# Windows x64 or ARM64 preview
tailshare drive project --peers A --ttl 15m SNAPSHOT
```

Share the snapshot ID privately. It commits to the content and can identify matching data. Every mirror must publish identical bytes independently and authorize the reader. The reader chooses up to 16 different pinned devices. A peer cannot add mirrors. A failed or corrupt extent can be fetched from another source. Fetch rotates requests across mirrors with up to four concurrent reads, bounded by the local stream setting. Only an explicit local basis file can supply matching data. Its bytes and index stay local. The aggregate size is bounded by the configured quota per snapshot, without reserving that space against concurrent exports. Use a private output directory on a filesystem supporting hard links. A complete download uses a temporary file and an exclusive final link.

The [local player bridge](dav.md) exposes a temporary session URL. Treat it as a secret. The CLI writes raw bytes for cat. Each returned extent is verified before use. Pipes cannot retract data if later reads fail. A full get also verifies the aggregate SHA-256 before publication. Partial v2 is for push transfers. Drive fetches do not yet persist interrupted staging files.

## Windows projection

The experimental project command uses the system [Cloud Files API](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/nf-cfapi-cfregistersyncroot). Use a supported local NTFS profile and test in a disposable Windows account before relying on it. It creates a new random folder in the profile and a read-only TailShare.bin placeholder, without mounting a drive letter. The process must remain running. No WinFsp code, kernel driver or system service is bundled. No provider starts at login. Local programs, antivirus or indexers may cause reads.

TailShare requests partial hydration and supplies [aligned ranges](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/ns-cfapi-cf_operation_parameters) in at most 1 MiB pieces. Two concurrent callbacks can populate a one-page RAM cache plus the verified extent cache. Windows can retain downloaded bytes on disk independently. Revocation only stops future access to the publisher. A clean stop disconnects the provider and calls [CfUnregisterSyncRoot](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/nf-cfapi-cfunregistersyncroot) for its own folder. A fully hydrated file may remain locally. Partial placeholders can be removed by Windows. Never place other files in this folder. A crash or forced termination can leave registration or data behind. Real Explorer lifecycle testing is pending.

## Wire contract

The SDK requires the normal peer identification and pinned mutual TLS handshake for every GET. The exact routes are `/v5/drive/<id>/index` and `/v5/drive/<id>/<zero-based-ordinal>`. The response is either an exact Content-Length with status 200 or an error. File paths and directory names are never supplied by readers. The lowercase ID is SHA-256 over the binary index. The index begins with the 32-byte file SHA-256 followed by at most 262144 records consisting of a big endian uint32 length and 32-byte SHA-256. The sum of lengths gives the size. The final extent can be short. Others range from 256 KiB to 4 MiB. Gear boundaries in internal/core/drive.go use a 1 MiB target. Indexing performs a complete initial read and is separate from the normal fast send path. Changing an open file invalidates affected reads. Cached verified extents can still be consumed. Close the publisher engine to stop serving.

## Cross-platform target and acceptance criteria

This section is a plan. The current wire format describes a single snapshot. A device browser needs a versioned directory catalog first. Each export must be explicitly enabled and scoped to selected peer pins, a source and an expiry. Give each node an opaque identifier scoped to the export. Never accept native paths from the reader. Authorize listing and reading separately, including after a profile change. Cap page size, depth, metadata and concurrent reads. Reject links and path escapes.

| Platform | Preferred integration | Fallback |
| --- | --- | --- |
| Windows | Cloud Files API, starting with the existing experimental placeholder | In-app browser and explicit export |
| Linux | Optional [FUSE](https://docs.kernel.org/6.0/filesystems/fuse.html) mount for the current user | In-app browser and explicit export without mount privileges |
| macOS | [File Provider](https://developer.apple.com/documentation/fileprovider) extension in Finder | In-app browser and explicit local copy |
| Android | [DocumentsProvider](https://developer.android.com/reference/android/provider/DocumentsProvider) and seekable [proxy descriptors](https://developer.android.com/reference/android/os/storage/StorageManager) in TailSocks | Read-only content URI or a bounded local copy |
| iOS and iPadOS | File Provider extension in Files, subject to app signing and platform capabilities | In-app browser and explicit export via the share sheet |

The portable layer should expose list, stat, range reads and cancellable export. Adapters can request a complete verified copy when the host only supports whole-file access. Keep the existing loopback player bridge opt-in. Avoid opening a local port just to serve a system file picker. Treat mobile publishing as available only while the host can keep the session live.

Before enabling each adapter, test listing, opening, seeking, revocation mid-read, offline recovery, cache eviction and cleanup after restart. Check that pairing alone reveals no filenames. Keep writes, deletion and remote execution outside the read-only contract.
