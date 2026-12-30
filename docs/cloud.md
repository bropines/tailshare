# Experimental Windows folder projection

Use a disposable local NTFS profile on Windows x64 or ARM64 with the [Cloud Files API](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/nf-cfapi-cfregistersyncroot). On Windows x64 the [integration test](../tests/windows-cloud/run.ps1) verified registration, a 4 KiB hydration request at 36 MiB, a hash-checked copy through Explorer Shell automation, and unregistration. An ordinary open hydrated the remaining ranges. ARM64 runtime behaviour is unverified.

Pair the two peers first. On the publisher, share a folder with the reader's trusted ID and leave the process running.

```powershell
tailshare drive share --peers READER_ID --ttl 1h C:\Data\Example
```

On the reader, inspect the publisher's catalog and project it.

```powershell
tailshare drive ls --peers PUBLISHER_ID
tailshare drive project-folder --peers PUBLISHER_ID --ttl 15m --ram 32 --disk 0
```

Open the returned JSON `path` in Explorer. The `entries` count includes implicit parents and empty folders. Keep the command running for the duration of the projection. For one known snapshot use `tailshare drive project --peers PUBLISHER_ID SNAPSHOT_ID`, which returns a path to `TailShare.bin`.

## Behavior and limits

- Each invocation creates a fresh directory under the reader's profile. The folder hierarchy is local. File contents use [read-only placeholders](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/nf-cfapi-cfcreateplaceholders). The catalog stays fixed for the session. Restart to see changes. Local edits never propagate to the publisher.
- The provider rejects unsafe components, device names, conflicting paths and reparse points in the profile or output directories. It allows the Cloud Files tag on the registered root. The tree is limited to 4,096 entries including parents and 32 components per path.
- Reads use the snapshot ID from the catalog and the selected pinned peer. The SDK verifies the index and data blocks. The provider checks the size and sends aligned ranges in chunks of at most 1 MiB. A failed verification fails the read. Catalog requests share one active SmartReader. Cache sizes use MiB. Optional `--prefetch` enables read-ahead outside low-power mode.
- Explorer, antivirus software and indexers may cause downloads. Windows can retain hydrated bytes even with `--disk 0`. Treat files as coming from the publisher. Only project a folder whose contents you trust.
- A [cancelled fetch](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/ne-cfapi-cf_callback_type) stops overlapping work for the same request. On timeout or graceful shutdown TailShare cancels readers, waits for callbacks, disconnects, [unregisters its root](https://learn.microsoft.com/en-us/windows/win32/api/cfapi/nf-cfapi-cfunregistersyncroot) and tries to remove empty directories. Fully downloaded files can remain. Avoid placing other files there. A crash or forced exit may leave files or a registration behind.
