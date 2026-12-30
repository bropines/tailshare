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

## Background service

See [daemon integration](daemon.md) for admission, roles, host verbs and independent scheduler lifetime. Job.Peer is a profile alias. Job.Kind is a short content type. Both are optional. The private IPC table holds 512 records so incoming offers and recent delivery results fit alongside a full 256-entry file outbox. The direct ipc.Serve example is for an in-process channel. Applications connecting processes must authenticate their endpoints.
