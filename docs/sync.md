# Two-way folder sync

Run one exchange at a time between two verified desktop peers. Both must be
able to accept TailShare connections over Tailscale. Close any other listener
on each machine first. Choose dedicated, backed-up directories on local
filesystems with hard-link support. Keep them idle during an exchange.

Start the first host and wait for `TailShare: listening` on stderr.

```sh
tailshare sync exchange --peer ID_B --share notes --accept --max-bytes 1073741824 --listen ./notes
```

On the second host use the same share name and the other peer's verified ID.

```sh
tailshare sync exchange --peer ID_A --share notes --accept --max-bytes 1073741824 ./working-copy
```

Repeat both commands for each round. The default deadline is 30 minutes.
Adjust it on each side with `--timeout 2h`. Both peers bind the usual port.
The `--listen` side receives the first manifest. The other side sends first.
Each command grants consent to read and update the entire selected directory,
including hidden files. File names, sizes and SHA-256 values are disclosed to
the selected peer. The share name helps prevent accidental mismatches and is
not a password. Only sync with a peer trusted to supply files for this directory.
Avoid startup folders, application configuration and repositories with hooks.

## What changes

* The first exchange combines files from both sides. A one-sided edit since
  the common checkpoint replaces the previous content on the other host.
* Concurrent edits preserve both copies. The lower SHA-256 in hexadecimal
  order gets the original path. The other gets a suffix such as
  `.conflict-b941027be117`. This rule ignores clocks. Review the paths in
  the JSON `conflicts` field and merge the files manually.
* By default a missing file is recreated from the surviving copy. To propagate
  deletions, add `--delete` on **both** hosts. A surviving copy unchanged
  since the common checkpoint moves to local trash. An edit wins over a
  deletion. A rename behaves like a deletion and an addition.
* With no matching checkpoint, both sides keep the union of files and treat
  differences as conflicts. Use a distinct share name for each folder pair.
* The SDK exchanges manifests, then sends missing content once per distinct
  SHA-256 using authenticated batches. Each host checks its incoming changes
  against `--max-bytes`, counting all newly written copies, even if content
  already exists locally. The SDK inbox quota also applies to staging.
  Reserve extra space for temporary data and history. The JSON `sent` and
  `received` counters count distinct file payload bytes before compression,
  excluding manifests and local copies.

## History and trash

List local records as newline-delimited JSON. Copy an `ID` from a record with
`Kind` equal to `version` or `trash`. Restore works offline.

```sh
tailshare sync history ./notes
tailshare sync restore --version VERSION_ID ./notes
```

Restore verifies the saved content and archives any differing current file
before replacing it. The next exchange treats a restoration as a local edit.
Only files replaced or removed by TailShare are archived. Files manually
deleted outside TailShare may have no local history.

History resides in a private `sync-<hash>` directory under the desktop
configuration root, keyed by the absolute folder path and shared across local
profiles using that path. Versions are plain files protected by local account
permissions, retained without automatic pruning. Checkpoints are separate
for each profile, peer ID, certificate pin and share name.

## Limits and recovery

Sync covers regular file contents and their relative paths. Empty directories,
permissions, modification times and other metadata are outside the exchange.
The scanner limits a tree to 4096 entries including directories and the root,
32 path components, 1024 bytes per path and 1 TiB of file contents. Links,
special files, unsafe names, case or Unicode collisions and file/directory
conflicts require manual resolution. A conflicting sibling that already holds
unrelated content also stops the exchange.

Incoming files are staged and verified before installation. Publication is
per file. A failure can leave some changes applied. Both hosts rescan and
exchange the final tree digest before recording a checkpoint. After an
interruption, inspect both folders and run another round. If a crash leaves
a reserved `.tailshare-sync-*` file, move it outside the folder and inspect
its contents before retrying. It can contain an earlier local copy.

The existing `sync push` and `sync inbox` commands remain independent one-way
batch operations with separate checkpoints.

## Incremental folder delivery

Pair the two Tailscale devices first and verify both TailShare fingerprints.
Use a dedicated source folder. The scan includes hidden files. Preview the paths
before granting access or sending sensitive material.

```sh
# Sender
tailshare sync push --peer RECEIVER_ID --dry-run ./Photos

# Receiver, in a separate terminal on the other device
tailshare sync inbox --peer SENDER_ID --accept --max-bytes 536870912 --timeout 5m --output ./Photos-001

# Sender
tailshare sync push --peer RECEIVER_ID ./Photos
```

The receiver grants one pinned sender permission to deliver **one batch**
within the byte limit and timeout (default 30 minutes). Any batch from that
sender can use this permission. For manual review, use the normal interactive
receiver instead. Close any other receiver before starting `sync inbox`.
The SDK verifies the transfer and keeps it in the private inbox. Optional
`--output` copies it to a new directory under an existing parent. Use a fresh
destination for each run. A failed export can leave an incomplete copy.
The sender's receipt confirms inbox delivery, independent of export.

Repeat `sync push` to deliver only new directories and new or changed files,
preserving relative paths. Each batch is separate. Neither one-way command merges,
overwrites or removes received files. A source rename creates a new entry.
An unchanged run sends no offer, so a waiting receiver can be stopped.
Run one push per folder and peer at a time.

The sender records hashed path names, sizes and modification times under
the active profile, keyed by source path, peer ID and pin. Rejection, failed
delivery and previews leave the checkpoint untouched. A lost receipt may
cause duplicate delivery. Use `--full` after restoring a receiver, or if an edit
preserved size and modification time. The scan does not compare remote content.

Each scan permits up to 4096 entries including the root, 32 path components
and 1024 bytes per relative path including the root name. Links, special files
and ambiguous names fail the scan. A batch has a 1 TiB ceiling, subject to
receiver quota and SDK limits. Send smaller subfolders separately when needed.

Exchange stages a verified private copy of each distinct outgoing blob under the configuration root before sending. Allow free space for this snapshot as well as incoming files and version history. Normal exits remove the outgoing copies. A crash can leave an `outgoing-*` directory. Inspect it only when no exchange is running.

## Optional power and network conditions

Both `push` and `exchange` accept `--ac` and `--network UUID`. A missing or unreadable condition prevents the start. During a run TailShare checks the selected conditions every 15 seconds and cancels the job when they fail. An in-progress filesystem operation may finish. Schedule another invocation to resume reconciliation. No scheduler is installed.

- Linux checks external power supplies reported by sysfs. Obtain the UUID from `nmcli -f NAME,UUID,TYPE connection show --active`. Only active Wi-Fi and Ethernet profiles count.
- Windows checks external power and the approved physical network using Network List Manager. Supply the profile GUID without braces.
- macOS uses the AC power status reported by pmset. The UUID condition is unsupported and fails closed.

A network profile is a scheduling hint. It does not force the route or replace pin checks and mutual TLS.
