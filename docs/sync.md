# Incremental folder delivery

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
preserving relative paths. Each batch is separate. No operation merges,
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
