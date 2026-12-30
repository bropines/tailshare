# TypeScript client for local TailShare IPC

Use [client.ts](client.ts) from a trusted native host. It has no runtime
dependencies. [example.ts](example.ts) shows a cancellable queue viewer.
There is no browser server. Keep private keys, pinned identities, selection
tokens and the native bridge out of web pages and untrusted renderers.

## Host contract

Supply an async `Open` callback creating a fresh authenticated [C session](../../../docs/c-abi.md).
Use the same profile, role, server pin and client identity throughout one
client's lifetime. On a principal, grant, profile or key change, close and
discard the client. Use Observe for a jobs-only display.

- Open via `ts_ipc_open`. Use a private local endpoint and protected,
  independently provisioned credentials. Preserve the 64-bit handle
  natively. Throw on failure. Honor the supplied AbortSignal and close any
  session that completes opening after cancellation.
- `Transport.call(request, timeoutMs)` must invoke `ts_ipc_call` on that
  handle using UTF-8 byte lengths. Return `{status, line}`. Preserve the
  original numeric C status. For status 0 include the complete UTF-8
  response with its final LF, excluding the NUL. The C library assigns
  request IDs. Supply a separate 4097-byte reply buffer per call. Use native
  workers off the UI thread, allowing one long watch and separate actions.
- `Transport.close()` calls `ts_ipc_close` once to interrupt pending requests.
  Make this a no-throw cleanup operation. Keep native memory alive until
  all calls settle. Never log an unfiltered request, response or key.

```ts
import { TailShareClient, type Open } from "./client.ts";

export async function oneSnapshot(open: Open) {
  const client = new TailShareClient(open);
  try {
    return await client.next();
  } finally {
    await client.close();
  }
}
```

## Delivery and recovery

The first `next()` returns an immutable view with a full jobs snapshot.
Subsequent calls wait for a change. Only one may be pending. Each call
applies a complete bounded batch and returns a fresh immutable view.
A normal daemon watch timeout renews the watch. Native connection failures
(C status 2, 4 or 5) retry a read once on a fresh connection. Further errors
propagate. A client may retry a read later using host backoff. Authentication
errors and invalid responses never trigger automatic reconnect. Close the
client to stop a watch. Numeric values outside JavaScript's safe integer
range fail validation instead of silently rounding counters.

The client discovers supported methods on every connection. It uses
[state.snapshot and state.watch](../../../docs/ipc.md#optional-controller-replay)
when advertised to Control, keeping the epoch and cursor in RAM. On
`expired` it rebuilds the view. Legacy and Observe sessions use
`jobs.snapshot` and `jobs.watch` with a fresh snapshot after reconnect.

`action(verb, peerAlias, handle, operation?)` requires a discovered Control
session. The verb omits the `host.` prefix. Resolve paths and consent in the
native host and use opaque handles issued there. The optional fourth
argument is a 32-character lowercase hex operation ID for negotiated
idempotent enqueue only. Actions are never retried. After a disconnect or
timeout inspect state and reconcile the operation before user-directed
recovery. A failed call does not prove that the action was cancelled.

## Tests

Run in this directory with Node 24 and TypeScript 5.9 or later.

```sh
node --test client.test.ts
tsc --strict --module esnext --target es2022 --allowImportingTsExtensions --noEmit client.ts example.ts
TAILSHARE_NODE="$(command -v node)" go test -count=1 -run TestNative .
```

The optional Linux integration test needs Go, cgo and a C compiler.
It builds the real IPC shared library in a temporary directory, creates
fresh identities and a private Unix socket, then checks discovery, a host
action, delivery of the resulting state change and rejection of duplicate
use. Its serialized test helper is dedicated to that fixture.
