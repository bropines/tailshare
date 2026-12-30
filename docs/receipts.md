# Delivery receipts for chunked files and batches

The receiver normally retains the result of a chunked transfer in memory for
two minutes. To recover after a restart, configure the receiver before serving.

```go
cfg.ReceiveDir = filepath.Join(profile, "incoming")
cfg.ReceiptDir = filepath.Join(profile, "receipts")
engine, err := tailshare.New(cfg)
```

Use a dedicated private absolute directory outside the inbox. Keep the inbox
path, receipt directory and both identities stable. Multiple engines in the
same process can share the directories. Do not share across processes, grant
other users write access or put either directory in a published Drive.
An empty ReceiptDir keeps the in-memory behavior. This is separate from the
partial-download cache. v1 PUTs, one-pass streams and messages have no
persistent receipts.

## What the receipt means

The receiver validated all bytes and published the transfer into its private
inbox. The host can subsequently move or delete the file. The result says
nothing about export, opening the file or notification delivery.

- Each wire operation needs a fresh random 128-bit ID encoded as lowercase hex.
  A re-offer with an already journaled ID is refused. A new ID for the same
  source is a new transfer and still needs consent.
- An ordinary sender retries the same POST /v2/finish request after a lost
  response. Fast sends must include the same final SHA-256. A match can now
  survive a receiver restart. Duplicate finishes do not republish a file or
  emit another received event. OnDelivered can fire for each response written.
- The SDK outbox retains the original operation ID and pin for reconciliation.
  If using an outbox, call Reconcile for an uncertain job. The underlying
  Engine.CheckDelivery(ctx, peer, pin, wireID) sends a read-only authenticated
  GET /v5/receipts/<wireID>. Never substitute a local Event.ID, tag or outbox
  job ID for the wire ID.
- A true result confirms delivery. False with no error means the receiver has
  no positive record. ErrBusy means the operation is still pending. Legacy
  receivers may return ErrProtocol. An error, absent receipt or expired entry
  leaves delivery uncertain. Do not silently send a second copy.
- CheckDelivery is a control operation bound to the peer and certificate like
  abort. It does not grant payload access, rerun consent, commit a pending
  transfer, expose a filename or call OnDelivered. Removing the pin prevents
  further access. Receipts do not confer permission to initiate new transfers.

## Storage and failure boundaries

The journal key binds the local certificate, canonical inbox path, peer ID,
pinned certificate and operation ID. A record stores a timestamp, random local
inbox ID, optional final digest and corruption checksum. No original name,
manifest or payload is written. Treat hashes as private metadata. Records are
trusted local state. Their checksums detect accidents and do not authenticate
an attacker-controlled directory.

The limit is 512 files of at most 256 bytes each plus filesystem overhead.
After 24 hours records stop answering queries. A clock correction of up to
five minutes backwards is tolerated. More distant future timestamps fail validation. Startup, access and capacity
pressure clean up expired records. At capacity the oldest records may be
evicted earlier to free a page of slots. No background timer runs.

A staged record is synced before publishing. A staging error prevents
publication. After publishing the payload, the SDK tries to flush the inbox
directory, promote the record and flush the journal directory before sending
the payload event. Close waits for this callback to return. If the process crashes between renames, the next lookup checks
for the original, previously absent local destination. A pending record alone
cannot prove delivery. If promotion fails and the destination has already
been moved or deleted, the outcome can remain unknown. Directory flushes are
best effort where the platform permits them. The protocol does not guarantee
exactly-once delivery across arbitrary storage failures or loss of the journal.

## Optional readback scheduling

Config.ParallelSync overlaps File.Sync with the full final SHA-256 pass for
single files of 16 MiB or more. For batches it can verify two files at a
time when MaxStreams permits and MarkFile is unset. Default off. LowPower, an eco profile and
hot-device resource limits keep sequential operation. A receiver always
waits for all PUTs and both operations before publishing. Hashing an earlier
prefix and trusting file timestamps could miss an intervening modification.
Compare locally with `go test ./internal/core -run '^$' -bench BenchmarkVerifyReadback`
using a temporary directory on the target filesystem. The benchmark times
readback and flush, excluding generation and writing of the source data.

## Concurrent journal access

Engines sharing a journal coordinate reservations, pruning and publication
within that directory. A pending file counts toward the limit immediately.
Lookups return busy during the write and directory flushes. Different
journals can make progress independently. No persistent index or extra
worker is required. A reservation still counts directory entries to respect
the on-disk limit.

To measure stage and abort overhead with 400 existing records per journal,
run the following on the target filesystem. The benchmark excludes payload
transfer and final publication.

```sh
go test ./internal/core -run '^$' -bench '^BenchmarkReceiptStage$' -cpu=4 -count=3 -benchmem
```
