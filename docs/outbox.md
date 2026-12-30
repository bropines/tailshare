# Desktop file outbox

Use the CLI to schedule a regular file for an already paired Tailscale device, even while the recipient is offline. Replace the sample IDs with stable IDs from `tailshare peers`. Each command prints the current profile, groups and remaining jobs as JSON. Keep that output private.

```sh
tailshare outbox group work PHONE_ID TABLET_ID
tailshare outbox add --at 2027-03-01T10:00:00+03:00 '@work' ./report.pdf
tailshare outbox add PHONE_ID ./photo.jpg
tailshare outbox list
tailshare outbox run
tailshare outbox retry JOB_ID
tailshare outbox remove JOB_ID
tailshare outbox ungroup work
```

- **Scheduling.** `run` performs one pass over due jobs for the active Tailscale profile. Schedule it periodically under the same OS user with Task Scheduler, launchd or cron. The CLI installs no background service. Only one outbox command can run per profile at a time. To manage jobs with local Tailscale stopped, use `tailshare outbox --profile PROFILE_HASH list` or substitute an editing command. Save the profile hash from `list` while connected. Sending always requires a live matching profile.
- **Recipients.** A group holds up to 32 distinct pinned IDs. Creating it again replaces its members. Adding creates one job per member, up to 256 jobs total. Changing or deleting a group leaves existing jobs intact. Remove those jobs separately. A job binds the local certificate, peer ID and verified peer certificate. Key changes require review and requeueing. Every delivery uses the ordinary mTLS file offer and receiver consent rules.
- **Storage.** The private profile's `outbox.json` holds absolute paths, sizes, SHA-256 digests, fingerprints and scheduling metadata in plaintext. Keep the original in place. Enqueueing reads it once. Each online attempt stages a private copy and checks its digest before sending, so reserve free space equal to the file size. The temporary copy is removed after the attempt or on the next outbox command after a crash. Only explicit file selections are supported. Direct interactive sends use their usual fast path.
- **Results.** A successful pass can leave jobs undelivered. Inspect `items`. Delivered jobs disappear. Offline and transient failures remain `pending` with delays of 1, 2, 4, 8, 16, 32 and 64 minutes. The eighth failure stops retries. Each transfer has a 30-minute deadline. A lost acknowledgement can cause duplicate delivery.
- **Manual review.** Automatic attempts stop on `rejected`, `untrusted`, `source` (changed file or staging error), `failed` (protocol error or exhausted attempts) and `uncertain` (worker interrupted). Check with the recipient before retrying uncertain deliveries or reoffering rejected files. `retry` resets the attempt count and makes the original selection due immediately for the next run. It preserves all identity and content checks. `remove` drops only the local job.

## SDK and daemon queue

`Engine.OpenOutbox` uses its own private `queue.json` and persistent payload copies. Keep one process per directory. The daemon can enforce that ownership with `ExclusiveProfile` (see [daemon configuration](daemon.md)). Handles within a process serialize index transactions per canonical directory. Slow storage in one profile can run independently from other profiles.

- Every lookup reads the bounded index and checks its SHA-256 against the last fully validated snapshot for that handle. This detects content changes even when size and modification time stay the same. Indexes of up to 512 KiB can reuse their decoded state and read buffer. Larger valid indexes are decoded on every read. The digest is a cache key. Keep write access private to the service.
- Claiming one delivery now selects a due job in a single pass under the directory lock. A job becomes durable as `uncertain` before any network operation. The final state is a separate commit. When the on-disk job has changed during transfer, the worker reports a conflict and leaves the changed job and its payload intact.
- A successful claim still needs the file flush, atomic replacement and directory flush on platforms where supported. Cancellation and restart keep the existing delivery and reconciliation rules.

Run `go test ./internal/core -run '^$' -bench '^BenchmarkOutboxIndex' -count=3 -benchmem` to measure a warm local index with one admission record per job. The benchmark measures listing and checking a future job, excluding network operations and writes.
