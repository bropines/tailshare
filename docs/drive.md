# TailShare Drive developer preview

Drive publishes either a directory catalog for one paired reader or a single immutable file for multiple readers. Only an explicit publisher binds the Tailscale port. Stop any other receiver on that profile first. A normal TailShare receiver serves no Drive content. Use a private test file for the preview.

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

The SDK requires the normal peer identification and pinned mutual TLS handshake for every GET. The opt-in catalog at `/v5/drive/catalog/index` returns JSON rows with name, dir, size and id. File routes are `/v5/drive/<id>/index` and `/v5/drive/<id>/<zero-based-ordinal>`. The response is either an exact Content-Length with status 200 or an error. File paths and directory names are never supplied by readers. The lowercase ID is SHA-256 over the binary index. The index begins with the 32-byte file SHA-256 followed by at most 262144 records consisting of a big endian uint32 length and 32-byte SHA-256. The sum of lengths gives the size. The final extent can be short. Others range from 256 KiB to 4 MiB. Gear boundaries in internal/core/drive.go use a 1 MiB target. Indexing performs a complete initial read and is separate from the normal fast send path. Changing an open file invalidates affected reads. Cached verified extents can still be consumed. Close the publisher engine to stop serving.

## Folder catalog

Enable Drive in desktop settings. Select a paired device, choose a folder and review the confirmation. The reader can list and copy the entire tree, including hidden files. Use a dedicated folder. One publication is active at a time. Stop it explicitly or let it expire after an hour. Closing the profile revokes the publication. Indexing reads the tree once, with up to 4,096 entries, 32 path components, 900 KiB of catalog JSON and 262,144 extents. Ordinary push transfers use a separate path and can start before hashing completes.

```sh
tailshare drive share --peers READER_ID --ttl 30m ./Documents
tailshare drive ls --peers PUBLISHER_ID
tailshare drive pin --peers PUBLISHER_ID --ram 16 --disk 2048 --prefetch SNAPSHOT
tailshare drive offline PROFILE list
tailshare drive offline PROFILE get SNAPSHOT ./new-file
tailshare drive offline PROFILE remove SNAPSHOT
tailshare drive offline PROFILE clear
```

The pin command prints PROFILE and the snapshot ID. Offline CLI operations work without Tailscale. Desktop applications select the cache via the current profile and can open a pinned file while the publisher is offline. Pinning requires a disk budget. See [cache limits](cache.md). The default RAM and disk budgets are zero. Optional read-ahead is disabled in Eco mode. Desktop preview accepts up to 64 KiB of UTF-8 text. Image previews load a complete JPEG or PNG of at most 16 MiB and 16 million pixels on demand. The desktop backend verifies the full SHA-256 and re-encodes a thumbnail up to 320 × 320. Web clients have no export, pinning or publication commands.

## Read-only adapters

- [Windows Cloud Files](cloud.md) uses Explorer placeholders. The OS may keep hydrated files. Test on a disposable profile first.
- [Linux FUSE](../fuse/README.md) runs separately under the current user. GNOME and macOS can also use a temporary loopback URL.
- [Apple File Provider](../apple/README.md) needs a signed host and extension. Files download on demand as verified copies.
- Android integration lives in TailSocks. Access through the system picker is optional.

`tailshare drive dav --peers PUBLISHER_ID --ttl 30m` prints a private loopback HTTP URL. The URL grants local access to a fixed catalog. Keep it out of logs, browser history and chat. The bridge supports OPTIONS, PROPFIND at depth 0 or 1, HEAD and GET with a single range. It rejects writes, redirects to other hosts and browser-origin requests. It serializes reads and can retain one reader across requests for two seconds before rechecking the remote index. Cached bytes and metadata may outlive revocation. End the local bridge to discard its catalog. GUI mounts use memory only inside TailShare. System caches are independent.

These adapters never propagate local writes. Use [sync exchange](sync.md) for two-way edits.
