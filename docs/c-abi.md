# C ABI for the local daemon

[bindings/c](../bindings/c) is an optional Go module. Its shared library
connects an application to an existing TailShare service on the same machine.
The service owns the transfer engine, device permissions, queue and data.
C, C++, Rust or another FFI client can control the approved IPC operations.
The binding does not start a daemon, generate keys, accept arbitrary network
addresses or expose the daemon's private key.

## Build and run

Use Go 1.27.5 or later, cgo and a C compiler matching the target architecture.
Build from a complete checkout so the SDK and local transport replacements
resolve to the same revision. On Linux, from the repository root:

```sh
cd bindings/c
go test -race ./...
go vet ./...
mkdir -p build
CGO_ENABLED=1 go build -buildmode=c-shared -o build/libtailshare.so .
cc -I. example/storage.c -Lbuild -ltailshare -Wl,-rpath,'$ORIGIN' -o build/storage
build/storage "$ENDPOINT" "$SERVER_PIN" < "$CLIENT_PEM"
```

On macOS use a .dylib output. On Windows use a .dll output and a
cgo-compatible compiler. Ship the library and [public header](../bindings/c/tailshare_ipc.h)
together. The Linux integration test builds and runs the C example against
a temporary, authenticated daemon. All its identities are test fixtures.
Applications must provision their own credentials before opening a session.

## Provisioning

1. Configure the daemon with a separate IPC identity and an explicit
   client fingerprint grant. Use the Observe role for status-only clients.
   The Control role can use the configured host operations. Never reuse
   the profile's transfer identity or a paired device certificate for IPC.
2. Obtain the daemon's lowercase SHA-256 leaf certificate fingerprint from
   a trusted host setting. Pass exactly 64 hexadecimal bytes. The client
   receives its own single certificate and matching private key in a combined
   PEM buffer up to 64 KiB. Protect the file with owner-only permissions or
   an equivalent ACL. Keep key material out of arguments and logs.
3. On Linux and macOS pass the absolute socket path in a private 0700
   directory. On Windows pass a 1–64 character local profile token made of
   ASCII letters, digits, underscores or hyphens. The
   [local transport](../transport/local) checks the OS identity first.
   [daemon.Authenticate](../daemon/auth.go) then checks the pinned TLS
   endpoint and waits for encrypted confirmation of admission.

## Calling convention

All lengths count bytes and exclude any terminating NUL. The caller owns all
memory. Provide valid, separate input and output buffers for the entire call.
The binding never retains C pointers. The caller can wipe its client PEM
buffer as soon as open returns. The library clears its temporary input copy.
The Go TLS runtime manages the parsed identity for the connection.

* `ts_ipc_open` returns a nonzero process-local handle through the output
  pointer on success. At most 32 registered handles are retained by one
  library instance. The daemon may impose stricter limits.
* `ts_ipc_call` takes one UTF-8 request object, optionally followed by
  one LF. Supply a reply buffer of at least `TS_IPC_REPLY_CAPACITY` bytes
  (4097). A smaller capacity fails before sending. The returned line is
  LF-terminated, followed by NUL. On success always parse the reply's
  `code` field before accessing `result`.
* `ts_ipc_close` interrupts pending calls and invalidates the handle.
  Always close an opened handle, even after a disconnect. Closing a session
  does not cancel jobs already owned by the daemon. Join calling threads
  before releasing their buffers. Keep the Go shared library loaded for
  the lifetime of the process.

Timeouts are in milliseconds from 1 to 86,400,000. The authentication phase
also has a five-second ceiling. The client serializes writes and routes
concurrent responses by ID. One outstanding watch does not prevent other
calls. Up to 34 requests can await a reply per handle. Server limits apply
independently. A call that times out after dispatch may still complete.
A response timeout frees the client slot immediately. The session keeps
up to 256 timed-out IDs to drain and discard late replies. Exceeding that
limit or failing a write closes the connection. Timeouts do not request
server-side cancellation. While earlier operations run, the daemon can
still return a busy response.
Never replay a command automatically after an ambiguous failure. Inspect
the daemon's jobs and reconcile uncertain deliveries first.

| C result | Meaning |
|---|---|
| TS_IPC_OK (0) | Successful open/close or a complete reply, including a possible daemon rejection |
| TS_IPC_INVALID (1) | Invalid input, timeout range, request shape or output capacity |
| TS_IPC_CLOSED (2) | Stale handle, closed connection or failed response framing |
| TS_IPC_AUTH (3) | Invalid client identity or failed TLS admission |
| TS_IPC_TRANSPORT (4) | Local connection or write failure |
| TS_IPC_TIMEOUT (5) | Client deadline elapsed |
| TS_IPC_BUSY (6) | Local handle or pending-call limit reached |

## IPC subset

Use the [IPC v1 methods and response schema](ipc.md). Omit `v` and `id`
from requests because the binding assigns both fields in write order.
The original reply includes both fields. The following lines illustrate
separate calls.

```jsonl
{"method":"storage"}
{"method":"resources"}
{"method":"jobs.snapshot"}
{"method":"jobs.watch","revision":0}
{"method":"job.get","handle":"job_9"}
{"method":"diagnostics","handle":"job_9"}
{"method":"peer.capabilities","peer":"phone"}
{"method":"host.enqueue","peer":"phone","handle":"selection_3a"}
{"method":"host.pause","peer":"phone","handle":"job_9"}
{"method":"host.reconcile","peer":"phone","handle":"job_9"}
{"method":"host.retry","peer":"phone","handle":"job_9"}
{"method":"host.cancel","peer":"phone","handle":"job_9"}
{"method":"host.accept","peer":"phone","handle":"incoming_5"}
{"method":"host.reject","peer":"phone","handle":"incoming_6"}
```

The host issues the opaque handles. A file path cannot substitute for an
authorized selection. A protocol `cancel` request accepts an earlier wire
ID as `target`. Use it only when the target ID is known. In particular,
do not guess request IDs from thread start order. For persistent jobs use
their opaque handles and explicit host actions. Retrying creates a fresh
offer and requires user authorization. The C example prints the storage
response for inspection.
