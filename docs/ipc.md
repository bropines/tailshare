# TailShare private IPC v1

The [ipc](../ipc) package lets a host expose selected SDK functionality to a local GUI, mobile bridge or language binding. Run the [in-memory example](../examples/ipc/main.go) from the SDK root.

```sh
go run ./examples/ipc
go test -race ./ipc
```

## Boundary and lifetime

Use [daemon.Service.ServeIPC](../daemon/service.go) for a profile with authenticated local clients. Its separate TLS identities and roles are configured by the host. Pairing with a device does not grant daemon access.

Low-level ipc.Serve takes ownership of an **already authenticated, private duplex connection**. It provides no authentication or encryption by itself. Use a private OS pipe/socket with appropriate access controls, or an in-process transport such as net.Pipe. Do not expose it on a public socket. The host must authorize the client for every status and diagnostic in the supplied tables. Give different principals separate tables unless each can access the entire profile. Cancel the session when grants, principal or profile change.

Close must unblock both Read and Write. The client must continuously drain responses, including after cancellation requests. EOF cancels outstanding requests. The server waits for handlers to return. A handler must honor its context, check current authorization and avoid blocking indefinitely.

## Framing and limits

Each request and reply is one UTF-8 JSON object terminated by LF, at most 4096 bytes including the LF. Requests use the exact field spelling below, with no duplicate keys or extra parameters. IDs are strictly increasing positive integers within a connection up to 9007199254740991. Start a new sequence on reconnect. Replies may arrive in any order. Invalid framing, malformed envelopes, unknown wire methods, wrong versions and repeated IDs close the session. A valid but disabled method returns a rejected code.

```json
{"v":1,"id":1,"method":"resources"}
{"v":1,"id":2,"method":"peer.capabilities","peer":"phone"}
{"v":1,"id":3,"method":"cancel","target":2}
```

The reply echoes v and id. Successful replies contain code "ok" and result. Failures contain a stable SDK ErrorCode without result or raw host error text. Result fields for SDK structures use the exported Go field spelling. Unknown response fields should be ignored. Parse byte and time counters as 64-bit integers. Durations use nanoseconds.

```json
{"v":1,"id":3,"code":"ok","result":{"requested":true}}
{"v":1,"id":2,"code":"cancelled"}
```

The default limit is four active calls, configurable from 1 to 32. One extra jobs.watch may wait without consuming an operation slot. Excess work receives busy. Writes are serialized with bounded pending responses. No per-event queue grows while a client is slow. The default operation timeout is 30 seconds. Set Config.HostTimeout separately for slow host operations such as staging multi-gigabyte files. Zero inherits Config.Timeout.

## Methods

| Method | Additional fields | Result |
| --- | --- | --- |
| session.info | none, only after advertisement | Version, role, available methods, limits and optional features. |
| peer.capabilities | peer | Capabilities from an authenticated network probe. Known=false indicates a legacy response. |
| storage | none | SDK StorageInfo. FreeBytes=-1 means unknown. |
| resources | none | ResourceStats from the supplied shared budget. |
| jobs.snapshot | none for first page, then revision and offset | Frozen job page with revision, items and optional next. |
| jobs.watch | revision | The latest revision as soon as it differs, or timeout. |
| job.get | handle | Latest Job snapshot. |
| diagnostics | handle | Latest available sender timings, stage, window, speed and retries. |
| cancel | target | requested indicates whether an earlier request was still registered. Its own final reply determines the result. |
| host.&lt;verb&gt; | peer, handle | Host-defined action returning an optional opaque handle and count. |

Aliases, verbs, handles, host state and status codes use 1–64 ASCII letters, digits, hyphens or underscores. Peer aliases resolve through Config.Peers. There is no address, path, command or raw message parameter. An alias outside the map returns untrusted. A disabled or missing host handler returns rejected. An unknown job or diagnostics handle returns offer.

## Optional capability discovery

Set `daemon.Access.SessionInfo` to advertise discovery. A client starts with the existing v1 `jobs.snapshot` request. **Only when the first page contains `"sessionInfo":true`** may it send the following request. Older daemons close connections on unknown methods. When the flag is absent, use the existing v1 subset. Repeat discovery on every new connection. Older clients may ignore this additional response field.

```json
{"v":1,"id":2,"method":"session.info"}
{"v":1,"id":2,"code":"ok","result":{"version":1,"role":"observe","methods":["cancel","diagnostics","job.get","jobs.snapshot","jobs.watch","session.info","storage"],"maxLine":4096,"maxActive":4,"maxJobs":512}}
```

The daemon derives `control` or `observe` from the authenticated client certificate. Use the methods list to configure controls. The server independently checks access on every request. For low-level `ipc.Serve`, set `Config.SessionRole` to the principal's role token, configure Jobs and register at most 32 host verbs for discovery. The label alone grants no permission.

## Reconnect and progress

1. Always request jobs.snapshot on a fresh connection, even if a previous revision is known. Keep reading pages while next is present. Pass that number as offset together with the original revision. A connection retains one frozen view in handle order, eight jobs per page. Starting another snapshot replaces it. Restart from the first page after expired.
2. Submit jobs.watch with the snapshot revision. Intermediate progress is coalesced. A changed revision returns immediately even when it changed before the watch began. After a change refresh the snapshot. After timeout issue the watch again.
3. For targeted refreshes call job.get and diagnostics using a local job handle. A progress count equal to the total still requires confirmation of delivery. Use the job's final state.
4. On disconnect discard pending request IDs. Reconnect and inspect existing jobs before retrying an operation with side effects. An interrupted connection does not prove that the operation failed. Never blindly replay a send.

```json
{"v":1,"id":4,"method":"jobs.snapshot"}
{"v":1,"id":5,"method":"jobs.snapshot","revision":42,"offset":8}
{"v":1,"id":6,"method":"jobs.watch","revision":42}
{"v":1,"id":7,"method":"job.get","handle":"job_9"}
{"v":1,"id":8,"method":"diagnostics","handle":"job_9"}
```

Keep ipc.Jobs and ipc.Diagnostics alive across sessions of the same authorized profile. Set records every state transition, including completion and cancellation. The host must handle ErrBusy when all 512 entries are occupied. Remove only records that can be retired. After process restart restore durable jobs from the host's outbox. The IPC tables alone are in memory.

Use Jobs.Observe and Diagnostics.Observe from the SDK event callback. They never wait for client I/O and may drop transient samples on lock contention. Progress only updates existing running jobs and cannot undo a terminal state. Always call Jobs.Set outside the callback for authoritative state transitions. Diagnostics retains 16 handle slots. Enable Config.Diagnostics on the SDK engine to produce [timing snapshots](adaptive.md).

## Host actions

A host registers each permitted operation explicitly in Config.Host. An adapter receives a resolved peer ID and an opaque token. Resolve the token against a host-owned, expiring selection bound to this principal, operation and peer. Reject reuse, stale selections and client-supplied paths. Retain normal pairing, ACLs and user consent.

```json
{"v":1,"id":9,"method":"host.enqueue","peer":"phone","handle":"selection_3a"}
{"v":1,"id":10,"method":"host.cancel","peer":"phone","handle":"job_9"}
```

The daemon exposes these actions only with the appropriate role and configured facilities. A protocol cancel targets an in-flight IPC request. A host.cancel targets a queued operation by handle. Closing the GUI does not stop jobs owned by an independent scheduler.

## Optional idempotent admission

Enable `daemon.Access.IdempotentEnqueue` alongside discovery, a durable outbox and a host `Open` resolver. Keep one process per outbox. Only a controller with enqueue access receives `"idempotentEnqueue":true` in `session.info`. For the low-level server, supply `ipc.Config.EnqueueOnce` in addition to the ordinary enqueue handler and implement the same retention guarantees.

Generate a random 16-byte `operation` per user action and encode it as 32 lowercase hex digits. Keep that key and the original selection until the admission outcome is known. The request ID still increases independently.

```json
{"v":1,"id":3,"method":"host.enqueue","peer":"phone","handle":"picker_b62a","operation":"b8cdb3070185e77a543f2eab65269393"}
```

If the response is lost, rediscover support, then repeat the exact selection, peer and operation with a fresh request ID. Never silently drop the operation field on retry. An in-progress copy may return `busy`. Admission and the snapshot index commit together. Once admitted, replay returns the original job handle and byte count without invoking the picker or scheduling another send. The admission record survives restarts and cancellation. This confirms queue admission only. Check job status and delivery receipts separately.

The operation key is scoped to the outbox owner and the authenticated local certificate. Reusing the key for a different recipient, changed recipient pin or different selection returns `rejected`. A different local certificate requires its own grant. Bind single-use picker handles to `daemon.ClientFingerprint(ctx)`, the intended peer and a short expiry. **Never recycle a handle**, including after restart. The index stores digests of the key and selection, job ID and size for all active and the latest 512 retired keyed jobs. An older daemon rewriting the index can drop this history. After eviction, downgrade or a change of identity, inspect state and obtain a fresh user decision before resubmitting. A failed admission may have consumed the original picker grant.

Without an operation field, `host.enqueue` retains its existing behavior. An explicit operation on a current server with the option disabled is rejected. C ABI clients use the same discovery procedure via `ts_ipc_call` and omit the envelope fields `v` and `id`.

## Background service

See [daemon integration](daemon.md) for admission, roles, host verbs and independent scheduler lifetime. Job.Peer is a profile alias. Job.Kind is a short content type. Both are optional. The private IPC table holds 512 records so incoming offers and recent delivery results fit alongside a full 256-entry file outbox. The direct ipc.Serve example is for an in-process channel. Applications connecting processes must authenticate their endpoints.

## Optional controller replay

Enable `daemon.Config.Runtime` and `daemon.Access.SessionInfo`. On each
authenticated connection, follow the existing `jobs.snapshot` and
`session.info` discovery sequence. Only a **Control** session with the two
state methods advertised can use this extension. Ordinary job snapshots
and revision numbers keep their v1 behavior. Observers receive no new
methods, status fields or configuration notifications.

A controller without a saved cursor first calls `state.snapshot`.

```json
{"v":1,"id":3,"method":"state.snapshot"}
{"v":1,"id":3,"code":"ok","result":{"epoch":"1234567890abcdef1234567890abcdef","revision":0,"state":{"online":true,"running":true,"workers":2,"workerCeiling":4,"drive":false,"transport":"tcp","maxStreams":4,"bytesPerSecond":0,"configRevision":1},"items":[]}}
```

The snapshot freezes the latest published settings and jobs under one lock.
It contains up to six jobs per page, sorted by handle. When `next` is present,
use it as `offset` and repeat both `epoch` and `revision`. Complete pagination
on that connection before advancing the cursor. An independent jobs snapshot
does not overwrite this view. The optional storage, diagnostics and resource
queries remain separate live measurements.

```json
{"v":1,"id":4,"method":"state.watch","epoch":"1234567890abcdef1234567890abcdef","revision":0}
{"v":1,"id":4,"code":"ok","result":{"epoch":"1234567890abcdef1234567890abcdef","revision":1,"changes":[{"remove":"job_9"}]}}
```

- A cursor consists of a 32-character lowercase hex epoch and a nonnegative
  53-bit revision. Never mix it with `jobs.watch` or `configRevision`.
  Keep it with the corresponding local snapshot for the same authenticated
  server, profile and principal. Discard both on any identity or grant change.
- `state.watch` returns the next one to six changes in order. Each change
  has exactly one field. Replace a complete job by handle for `job`, forget
  that handle for `remove`, or replace runtime settings for `state`. Advance
  to the returned revision **after** applying the entire response. When
  `more` is true, immediately request the next batch. A timeout is safe to
  retry with the previous cursor. This method shares the single extra
  watch slot with `jobs.watch`.
- After reconnect and discovery a saved cursor can go straight to
  `state.watch`. A process restart, history overrun, future revision or
  epoch mismatch returns `expired`. Discard stale state and fetch a new
  snapshot. The ring stores published transitions in memory, including
  removals. Progress samples may be coalesced before publication.
- Low-level users can call `Jobs.EnableState(initial, capacity)` once,
  then `Jobs.PublishState` for updates. Set `ipc.Config.State` only for
  controllers with full profile access and set `SessionRole` to `control`.
  Authentication and authorization remain the host's responsibility.
- The [C client](c-abi.md) accepts these requests using its existing API
  without the v and id fields. Never replay a host action after disconnect.
  Refresh state and resolve ambiguous operations with the host.

Optional `host.drive`, `host.transport` and `host.limits` use the existing
peer alias plus single-use selection handle. Only registered actions appear
in the controller inventory. The host checks and applies the exact locally
approved change. See [runtime controls](daemon.md#runtime).
