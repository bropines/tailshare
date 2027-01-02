# Drive and Sync through embedded ABI v1

The trusted local host opens an [embedded engine](embedded.md) with an optional
`drive` object and `acl` **string**. Omitting `drive` disables the operations
on this page. In this mode a valid [policy](acl.md) with `default: "deny"` is
mandatory. Network discovery and Tailscale membership alone grant no access.
Check `capabilities` before use. The Go engine, not the wrapper, manages
transport, peer authentication, cache and synchronization.

## Enable only the intended operations

Example ACL before serializing it into the `acl` string. The alias must be
listed in the profile's pinned peers. A reader needs `readDrive` and the
publisher needs a `drive` grant matching the selected root folder. Use
`writeDrive` with `send` on the writer and `receive` on the destination.
The two peers in a two-way plan each require `sync` for the same ID as well
as file grants for payloads. One-way plans require an explicitly granted
plan ID and batch and file privileges for ordinary inbox delivery.
Remove unused entries. A folder publication includes hidden files.

```json
{
  "version": 1,
  "default": "deny",
  "devices": {
    "other": {
      "drive": {"Pictures": "read"},
      "readDrive": true,
      "writeDrive": {"Docs": "receive"},
      "sync": {"notes": "both"},
      "send": ["file", "batch"],
      "receive": ["file", "batch"]
    }
  }
}
```

Example value of `drive` in the open request. Use `{}` for manual Drive
commands without persistence or plans. Both cache tiers and prefetch are
disabled by default. RAM is capped at 256 MiB, disk at 1 TiB and the SDK
memory budget also applies. Eco disables prefetch.

```json
{
  "ram_bytes": 4194304,
  "disk_bytes": 134217728,
  "cas_bytes": 33554432,
  "prefetch": true,
  "plans": [
    {
      "id": "notes", "peer": "other", "path": "/private/notes",
      "max_bytes": 67108864, "two_way": true, "resume": true,
      "history_entries": 64, "history_bytes": 134217728,
      "delete": false, "busy_retries": 4,
      "interval_seconds": 0, "timeout_seconds": 1800
    }
  ]
}
```

The host must approve every root and plan when configuring the profile.
Choose different existing, private absolute directories for each plan,
write grant and profile. Never include a mount point, another profile,
credentials, startup files or a directory controlled by another writer.
Use owner-only permissions (0700 on Unix) and restrictive Windows DACLs.
Files with multiple hard links are rejected. Keep the profile under the same
owner and stable while open. C callers must not pass commands or paths from
a remote peer directly to this interface.

## Commands

Each command is a JSON object with `op` and the fields below. The result has
`code` and optional `data`. Paged lists use zero-based `offset` (default zero)
and return `data.items` with at most 64 items and `data.total`. Validate
`code` first. Use a worker thread for blocking calls and keep consent polling
available on another thread. At most one outbound Drive data operation runs
per handle. Concurrent data calls return `busy`. Closing the handle cancels
work. For Drive data and cache commands, use the generated `_with_timeout`
or `WithTimeout` variant. The final integer argument is `timeout_ms` (0 for
the normal operation deadline, 1–86,400,000 for a shorter context deadline).
For example, Python's `engine.drive_catalog_with_timeout("phone", 0, 5000)`
requests the first page with a five-second timeout. Cancellation is cooperative.
A grant or publication uses `ttl_seconds` instead, between 1 and 86,400.
Stop, revoke, prompt and decision operations have no timeout argument.

| op | Fields | Effect |
|---|---|---|
| drive_publish | peer, path, ttl_seconds, optional times | Replace the current read publication. The ACL root matches the top-level directory name. Individual files require the wildcard Drive grant. |
| drive_catalog | peer, offset | Paged catalog. Snapshot files carry an id and optional modifiedMS. |
| drive_read | peer, id, offset, length, optional offline | Read a verified range, 1–524288 bytes, clipped at EOF. data.bytes is base64. data.size and data.sha256 refer to the full file. Each call opens and closes its reader. |
| drive_repair | peer, id, path | Build a new verified inbox file using matching extents from a user-selected, read-only local basis. Returns reused bytes. |
| drive_set_limit | quota | Change the live cache limit in bytes above the reserved CAS budget. Busy if existing allocations exceed the new limit. |
| drive_purge_revoked | peer | Remove stale pin generations, including all cached data for an alias removed from the profile. Preserves the currently authorized generation. |
| drive_fetch | peer, id | Verify the complete snapshot and save under a new name in the quota-controlled inbox. Returns path, size and sha256. This operation does not use offline pins. |
| drive_pin | peer, id, optional name | Pin a verified snapshot for offline reads. Requires disk cache. |
| drive_pins | peer, offset | List locally available pins under the current identity and ACL. |
| drive_usage | — | Disk cache counters, including Limit, Pins, SnapshotBytes and Active. |
| drive_clear | peer | Clear managed cache for that peer, including offline pins. |
| drive_grant | peer, share, path, quota, ttl_seconds, optional resume | Replace the current write grant. Resume stores verified prefixes in the private profile. |
| drive_write | peer, share, name, path, optional previous, resume | Send local path to relative remote name. An empty previous creates only. Replacement requires the exact previous SHA-256. |
| drive_discard | peer, share, name, path, optional previous | Ask to discard an idle partial on the destination. The original source is required. |
| drive_revoke | — | Revoke the write grant. |
| drive_stop | — | Stop read publication and revoke writes. |
| drive_prompt | optional id, offset | Poll for a write, discard or sync review. Code offer means none pending. |
| drive_decide | id, allow | Consume a fresh local review token once. |
| sync_status | — | Array of local plan states, with Handle, State and Code. |
| sync_run, sync_pause, sync_resume, sync_retry, sync_arm | id | Operate on a configured plan. Use the original plan ID without the sync- prefix. |
| sync_backups, sync_partials | id, offset | Private paged history or partials of an idle two-way plan. |
| sync_delete | id, name | Permanently remove one reviewed backup using its exact opaque name from sync_backups. |
| sync_clear | id | Remove only idle partials of this two-way plan. Returns bytes removed. |

Example requests on the reader after approval on the publisher

```json
{"op":"drive_catalog","peer":"other","offset":0}
{"op":"drive_read","peer":"other","id":"<snapshot-id>","offset":0,"length":65536}
{"op":"sync_run","id":"notes"}
```

## Optional content-addressed cache

Set `drive.cas_bytes` to a positive number no larger than `drive.disk_bytes`.
This sets the limit of one active CAS scope, carved out of the existing
managed profile quota. Ordinary snapshot pins can use the remainder.
A zero remainder leaves only online RAM reads and CAS. All scopes, including
retired peer credentials, share the disk ceiling. Under pressure an operation
can return `busy` until the host clears retained data. Lowering a quota does
not automatically delete existing pins. Each call opens and closes its scope.
Live counters such as Hits and Misses cover that call. Bytes and Blocks
reflect retained objects, including manifests.

| op | Fields | Effect |
|---|---|---|
| drive_cas_stats | peer | Read counters for the current peer and pin. |
| drive_cas_prime | peer, path | Index a local file the user explicitly approved for comparison with this peer. Returns id and stats. |
| drive_cas_fetch | peer, id | Verify an online snapshot, reuse matching extents and populate the cache. Returns sha256, size, reused and stats. No inbox file is created. |
| drive_cas_read | peer, id, offset, length | Same range format as drive_read, with online authorization and CAS reuse. |
| drive_cas_export | peer, id, path | Reconstruct an already cached snapshot locally. Path must name an existing private staging directory. The caller owns the returned temporary file, including deletion. |
| drive_cas_verify | peer | Check retained objects and discard corrupted ones, returning removed and stats. |
| drive_cas_clear | peer | Remove only this CAS scope. Ordinary offline pins remain. |

All CAS commands require a configured peer, current certificate pin and
explicit `readDrive` permission. A changed pin gets a separate scope.
`drive_clear` also erases old generations and snapshot pins for the selected
peer. Cache bytes are plaintext. Exports consume separate temporary space
outside the managed cache, never inside the profile, current grants or
configured sync plans. Use an isolated directory and remove exports after
use. There is no remote cache enumeration. A peer can infer which blocks
matched from online requests, so never prime unsolicited content.

Cache fills are best effort and subject to eviction. An online fetch can
verify all data even if some blocks do not fit. Use drive_pin when retention
is required and check drive_cas_export for a complete offline copy.
See [CAS](cas.md) for the block format and quota semantics.

## Confirmation and recovery

For each write, discard and two-way reconciliation poll `drive_prompt` on the
receiving engine (both engines for sync). One prompt may be pending. Review
`data.kind` and display the complete `data.review` as untrusted text.
A write review includes PeerID, Pin, Share, Name, Previous, Size and Discard.
A sync review includes ID, Peer, Pin, Send, Receive, Remove, Conflicts,
SendBytes, ReceiveBytes, Before and After. Approving a plan allows the
initial exchange of relative names, sizes and hashes before this review.

For reviews over 512 KiB, decode `data.bytes` from base64, request subsequent
pages with the same top-level `id` and the next byte offset, then parse the
concatenated JSON after reaching `data.total`. A partial review cannot be
approved. The token is local, one-use and expires after at most two minutes
or earlier if the protocol deadline expires. Reject on any parsing failure.
Never automate approvals or log tokens.

```json
{"op":"drive_prompt"}
{"op":"drive_decide","id":"<prompt-token>","allow":false}
```

For interrupted resumable writes repeat the exact request after checking
the previous outcome. A lost final acknowledgement can yield `uncertain`
even after a successful commit. **Keep the original reply** and compare
`data.sha256` with the destination digest before considering another write.
If verification is unavailable, ask the user to review the destination.
A blind retry can duplicate an operation. See [Drive writes](drive-write.md).

Use a typed method returning the entire reply for the **first** write.
The last argument specifies the timeout in milliseconds. Use `drive_write_raw`
in Python and Rust, `DriveWriteRaw` in C#, and `driveWriteRaw` in Swift and
TypeScript. C++, Kotlin and C always return the wire reply on ABI success.
The Python, C# and TypeScript checked methods also expose a returned digest
on the exception as `sha256`, `Sha256` and `sha256` respectively. Swift and
Rust checked errors retain only the code.

```python
reply = engine.drive_write_raw("phone", "Docs", "notes.txt", source_path,
                               previous="", resume=True, timeout_ms=60_000)
if reply["code"] == "uncertain":
    review_destination(reply["data"]["sha256"])  # application callback
elif reply["code"] != "ok":
    raise RuntimeError(reply["code"])
```

Up to eight plans share one scheduler and a locked profile subdirectory.
A zero interval disables periodic runs. A two-way peer may still initiate
an approved plan. Pause it to stop incoming rounds. Synchronization runs
only while the host is open and consumes no IPC listener. Deletions require
both peers to opt in. After failure inspect the plan's state before retrying,
and use sync_arm to allow the other endpoint to initiate a new round. See
[scheduler and history](sync-scheduler.md) for all limits and recovery rules.

Run the mTLS and local policy tests from the repository root

```sh
go -C bindings/c test -race -count=3 -run 'TestEmbedded(Drive|Sync|Review)' ./embedded
```
