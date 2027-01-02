# Embedded engine ABI v1

[RC.2 commands](embedded-rc2.md) · [Typed clients](embedded-languages.md) · [Drive and Sync](embedded-drive.md) · [Optional Tailscale](../transport/tsnet/README.md)

The [native engine](../bindings/c/embedded/) runs the Go transfer engine inside
the calling process. No daemon, admin rights, VPN service or child process is
required. For clients that delegate transfers to a separate process use the
[local IPC ABI](c-abi.md).

## Build and smoke tests

Use Go 1.27.5 or later, cgo and a matching target C compiler. Run from the
repository root. Choose the output for your platform.

```sh
go -C bindings/c build -buildmode=c-shared -o /tmp/libtailshare_engine.so ./embedded
go -C bindings/c build -buildmode=c-shared -o libtailshare_engine.dylib ./embedded
go -C bindings/c build -buildmode=c-shared -o tailshare_engine.dll ./embedded
```

Include [tailshare_engine.h](../bindings/c/embedded/tailshare_engine.h) and
load the library from a trusted path. Keep the Go runtime loaded until
process exit. Close each successful handle. Never pass a handle across
processes or between the engine and IPC libraries.

The Linux test script creates temporary profiles, binds only to loopback
and removes its work directory on exit.

```sh
sh bindings/c/embedded/check.sh
sh bindings/c/embedded/check.sh --rust --dotnet --swift --kotlin
```

The default checks cover Go with the race detector, C buffer and handle
errors, and Python transfers. The Python example rejects an offer, sends
UTF-8 text, transfers 5 MiB plus 19 bytes and independently checks SHA-256.
Extra flags can be combined or run independently.

| Flag | Requirements and coverage |
| --- | --- |
| `--rust` | Cargo with the locked serde_json dependencies. The [RAII client](../bindings/c/embedded/rust/src/lib.rs) exchanges text between two pinned engines. |
| `--dotnet` | .NET 8 SDK. The [C# client](../bindings/c/embedded/dotnet/Engine.cs) runs the pinned text example with deterministic disposal. |
| `--swift` | Swift with Foundation. The [module map](../bindings/c/embedded/swift/CShim/module.modulemap) links the shared library. Tests identity creation, status and stale handles. |
| `--kotlin` | JDK with JAVA_HOME and kotlinc. Optionally point KOTLIN_COMPILER_LIB to a directory containing Kotlin compiler and stdlib jars. Tests JNI status and close on a JVM. For Android package both native libraries per ABI and include [consumer rules](../bindings/c/embedded/kotlin/consumer-rules.pro). |

## Trust and profile ownership

Only trusted application code may supply configuration, JSON operations and
local paths. Do not expose this ABI as an unauthenticated network bridge.
Keep one owner per dedicated profile, across processes too. Use an absolute
path inside private app storage, with no symlink or untrusted writable parent.
Existing Unix profiles and child directories require owner-only permissions.
On Windows the host must set a user-private ACL.

1. Open a new profile with only `{"profile":"/private/path/to/device-a"}`.
   Inspect `{"op":"status"}` and close. Repeat on the second device.
2. Compare the full SHA-256 certificate pins out of band. Store the verified
   mapping in the host application's private settings. Never distribute
   `identity.pem`. A profile's private signing key remains on disk across opens.
3. Reopen with the other device's verified pin, stable local alias and
   numeric TCP endpoint. To receive, explicitly bind one local IP. An
   omitted listener leaves the engine outbound-only. Close and recreate
   the engine when any network mapping, profile or grant changes.

```json
{
  "profile": "/private/path/to/device-a",
  "listen": "192.168.1.10:28116",
  "peers": [
    {"id":"laptop","pin":"<64 lowercase hex characters>","address":"192.168.1.20:28116"}
  ],
  "streams": 4,
  "quota": 8589934592,
  "rate": 0,
  "eco": false
}
```

Replace the example addresses and placeholder before use. Peer aliases have
1–64 ASCII letters, digits, underscores or hyphens. Up to 256 unique peer
aliases, IPs and pins per engine. Source IP selects a candidate peer, then
the SDK verifies the certificate by mutual TLS. DNS, wildcard binds,
multicast, scoped and IPv4-mapped IPv6 addresses are unsupported. For IPv6
write `[address]:port`. A listening port of zero requests an ephemeral
port shown by status. A peer port of zero allows incoming connections only
from that peer. The direct TCP adapter requires one peer per source IP.
Use the Go SDK for a host-defined network identity resolver or dialer.

Options include streams (zero means automatic, maximum 32), quota in bytes
(default 8 GiB), aggregate upload rate in bytes/s (zero means unlimited)
and eco mode. V1 supports single files, images by MIME, text and links.
No remote command runs or opens a received object. Validate filenames
and content and apply OS download metadata when exporting from the inbox.

## Calling convention

Check `ts_engine_version() == 1`. All C calls return an integer status
except the version query. Status 0 indicates ABI success. Values 1, 2, 3
and 4 indicate invalid input, stale handle, initialization failure or busy
profile/capacity respectively. At most 32 profiles may be open. Concurrent
calls are supported with distinct buffers. Run blocking calls off UI threads.
A handle is an opaque 64-bit integer and carries no cross-process authority.

Pass the UTF-8 byte length excluding NUL, up to 131072 bytes. Use unique
lowercase field names and JSON types exactly as shown. Allocate a separate
writable reply buffer of at least `TS_ENGINE_REPLY_CAPACITY` bytes. No
pointer is retained. For a successful call, parse the NUL-terminated JSON
and inspect `code`. Only `ok` means the operation succeeded.

| Request JSON | Result when accepted |
| --- | --- |
| `{"op":"status"}` | `pin` and optional bound `address` |
| `{"op":"send","peer":"laptop","kind":"file","path":"/absolute/report.pdf","mime":"application/pdf"}` | Local asynchronous `id`. Optional display `name` defaults to the basename. |
| `{"op":"send","peer":"laptop","kind":"text","text":"Hello"}` | Local `id`. Use `"kind":"link"` for a supported URL. |
| `{"op":"poll","timeout_ms":1000}` | One `event`, or code `timeout`. Zero or omitted polls immediately. Maximum 60000 ms. |
| `{"op":"accept","id":"…"}` | Accept the specific incoming offer after explicit consent. |
| `{"op":"reject","id":"…"}` | Decline the offer. |
| `{"op":"cancel","id":"…"}` | Stop a job, keeping resumable data where supported. |
| `{"op":"discard","id":"…"}` | Stop a job and request partial deletion. Remote discard is best effort. |

Use one poll consumer. Route events by `id`, `peer`, `outgoing`, `kind`
and `type`. A send response only queues the worker. Its terminal event
is `sent`, `failed` or `cancelled` with a `code`. A lost acknowledgement
may leave delivery uncertain. Do not blindly retry. An incoming `offer`
carries metadata only. Show it to the user before calling accept or reject.
Only `received` publishes a verified private `path` or the message in
`text`. For links `text` contains the URL. Treat everything received as
untrusted data. Expired, failed, rejected or cancelled offers are terminal.
Progress includes `done`, `total` and optional `bytes_per_second`.

Keep polling while transfers run. Each engine allows 32 active sends and
128 queued events. It reserves terminal slots, may omit progress or
intermediate accepted notifications under pressure and returns `busy` on
new sends at capacity. Excess incoming offers remain unaccepted and expire.
An `overflow` poll result tells the client to drain the queue. Closing
interrupts polls and outstanding sends. Drain wanted results before closing.
A new send of the same stable file can resume partial data under fresh
consent. See [the Python loopback example](../bindings/c/embedded/python/loopback.py).

## Local packaging

These are source packages. Each host ships a matching native engine separately.
Use the [BSD notice](../LICENSES/BSD-3-Clause.txt) with redistributed SDK
sources and binaries and include dependency notices appropriate for your build.

- Rust can use a path dependency on `bindings/c/embedded/rust`.
- Build the Python wheel with `python -m pip wheel --no-deps bindings/c/embedded/python`.
- For .NET use a project reference or run `dotnet pack bindings/c/embedded/dotnet/TailShare.Embedded.csproj`.
- Add the Swift package at `bindings/c/embedded/swift` by local path in a full
  checkout. CShim imports the sibling ABI header. Configure the native library
  search path and ship the correct architecture in your application.
- Kotlin hosts include TailShare.kt, the JNI library and the engine library.
  Keep native method names using the supplied consumer rules. Test on the
  target ABI before distributing. The JVM checks use the desktop JVM.
