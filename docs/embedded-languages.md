# Embedded clients for seven languages

All clients call the [same C ABI v1](embedded.md) inside the trusted host process.
Choose the same native build as the target platform. Check `capabilities` before
using an option. A successful response with `data.features == 2` identifies this
operation set. A build may lack QUIC or embedded Tailscale. An application must
explicitly enable Drive, Outbox and other optional services. Keep a single owner
per private profile. Open a separate profile on each endpoint.

## One operation in each language

The following fragments assume an open engine, a verified alias named
`phone` and an explicit Drive read grant. The catalog starts at offset zero.
Check the returned envelope's `data.items` and `data.total`. Use the entry's
opaque `id` to read a range. A catalog entry can represent a directory.

| Client | Catalog query | All operations, including non-ok results |
| --- | --- | --- |
| [Python](../bindings/c/embedded/python/tailshare_engine.py) | `engine.drive_catalog("phone", 0)` | `engine.call_raw("drive_catalog", peer="phone", offset=0)` |
| [Rust](../bindings/c/embedded/rust/src/lib.rs) | `engine.drive_catalog("phone", 0)?` | `engine.call_raw(&json!({"op":"drive_catalog","peer":"phone"}))?` |
| [C#](../bindings/c/embedded/dotnet/Engine.cs) | `engine.DriveCatalog("phone", 0)` | `engine.CallRaw(new { op = "drive_catalog", peer = "phone" })` |
| [Swift](../bindings/c/embedded/swift/TailShare.swift) | `try engine.driveCatalog(peer: "phone", offset: 0)` | `try engine.callRaw(["op": "drive_catalog", "peer": "phone"])` |
| [Kotlin/JNI](../bindings/c/embedded/kotlin/TailShare.kt) | `engine.driveCatalog("phone", 0L)` | `engine.call("""{"op":"drive_catalog","peer":"phone"}""")` |
| [C++17](../bindings/c/embedded/cpp/tailshare.hpp) | `engine.drive_catalog("phone", 0)` | `engine.call(R"({"op":"drive_catalog","peer":"phone"})")` |
| [TypeScript](../bindings/c/embedded/typescript/engine.ts) | `engine.driveCatalog("phone", 0)` | `engine.callRaw({op:"drive_catalog", peer:"phone"})` |

The [generator](../bindings/c/embedded/generate.py) declares request methods
and their argument order. Older convenience methods for sending, cancellation
and polling retain their existing return types. Python, Rust and C# provide
link and discard flags. Generated methods take typed arguments, including
`Item` and `Part` for batches. Optional fields are explicit in method signatures.
Pass zero for an initial page, an empty string for a new file's previous
digest, or `false` for a disabled option. Drive data methods also offer
`_with_timeout` or `WithTimeout` variants with a final timeout in milliseconds.
Use the universal call to omit fields or supply future optional fields.

Kotlin and C++ return UTF-8 JSON strings. Parse them with your application's
JSON library and inspect `code`. The other clients provide a checked `call`
(`Call` in C#) that raises an error or returns a Rust `Err` on non-ok codes.
Use the raw call in the table when additional data matters on failure.
[Typed raw Drive writes](embedded-drive.md) preserve the destination digest
when a final acknowledgement is missing. Validate fields in
responses before displaying or acting on them. Native ABI failures are
reported separately even in raw calls. Calls are blocking. Keep a worker
available for decisions, and run exactly one event poller per engine.

## Opt in to capabilities

For [Drive, cache, history and two-way Sync](embedded-drive.md), provision
both endpoints with independent ACLs and host-selected folders. Never grant
write or delete privileges based on a network name alone. Example using
Python with an already verified device entry, a private profile directory
and a peer that has explicitly published a directory

```python
import base64
import json
from tailshare_engine import Engine

policy = {"version": 1, "default": "deny", "devices": {"phone": {"readDrive": True}}}
with Engine(trusted_library, profile, peers=[verified_phone],
            drive={"ram_bytes": 4 << 20}, acl=json.dumps(policy)) as engine:
    entries = engine.drive_catalog("phone", 0)["data"]["items"]
    for entry in entries:
        if not entry["dir"] and entry["size"] > 0:
            row = engine.drive_read("phone", entry["id"], 0, 4096, False)["data"]
            preview = base64.b64decode(row["bytes"], validate=True)
            break
```

All wrappers support the same resource controls, route selection, peer
diagnostics, transfer and stream commands, partial cleanup, Outbox, Drive,
Sync and registered extensions exposed by the embedded ABI. There is no
cross-language execution of arbitrary Go callbacks. The embedding host owns
UI, lifecycle, identity verification and policy. A grant change requires
closing and reopening the profile. Never forward a remote device's request
verbatim to this local interface.

To opt in to embedded Tailscale, ship the Full build. Call `network_login`
on an otherwise empty, outbound-only profile to start browser enrollment.
Inspect `network_status` locally. Treat the temporary sign-in URL as a secret.
After enrollment, close and reopen the same profile with
`"network":{"mode":"tsnet"}` and the approved pinned device mappings. For tsnet use stable Tailscale node IDs
as aliases and the matching numeric tailnet addresses. To request a paged
view of visible nodes, explicitly set `network.list_peers` and call
`network_peers` starting at offset zero. Listing a node does not pair it.
For unattended enrollment, provision the auth key using the provider's
auth key file mechanism at `<profile>/tsnet.auth`. Do not put keys in command-line arguments, logs,
or web pages. The Tailscale node and TailShare certificate serve independent
roles. If the requested backend is unavailable, report the error to the user.

## C++ and Node packaging

Include `cpp/tailshare.hpp` and the sibling ABI header, link
`libtailshare_engine`, and construct `tailshare::Engine` from trusted JSON.
The handle has one owner. Destruction closes the engine. Explicit `close()`
interrupts pending calls. Wait for calling threads before destroying the object.

The TypeScript wrapper uses a Node-API 8 addon from
[typescript/native.c](../bindings/c/embedded/typescript/native.c). Build using
the headers for your Node runtime. Load the addon from a trusted absolute
path in a native worker. For example, with CommonJS and a compiled wrapper

```js
const { Engine } = require("./engine.js");
const native = require("./native.node");
const engine = new Engine(native, { profile: privateProfile });
try {
    const { data } = engine.capabilities();
    engine.resourceUpdate("eco");
} finally {
    engine.close();
}
```

Generated methods and `call` are synchronous. If another action on the same
engine must proceed while a request is pending, invoke that request with
`callAsync` or `callRawAsync`. In particular, a synchronous `extensionCall`
on a host-defined provider would block its own JavaScript decision loop.
The native worker accepts two queued or running async calls per engine.
Use synchronous `extensionReply` or `driveDecide` for the decision after the
host has reviewed the exact request. Keep the decision loop running until
the transfer finishes. Explicit close cancels pending operations. Await
settlement of outstanding promises before terminating a worker. See the
[concurrent decision test](../bindings/c/embedded/typescript/check.cjs).

The native addon keeps the handle outside JavaScript and checks receiver
types. Explicitly close the engine before shutting down a worker. Do not
expose the addon or file paths to browser content. Numeric request parameters
must be safe integers. The separate [TypeScript IPC client](../bindings/c/typescript/README.md)
connects to a service in another process.

## Tests

From the repository root on Linux

```sh
python3 bindings/c/embedded/generate.py --check
sh bindings/c/embedded/check.sh
NODEINCLUDE=/path/to/include/node sh bindings/c/embedded/check.sh --typescript
sh bindings/c/embedded/check.sh --rust --dotnet --kotlin --swift
```

The first command checks generated methods and scans the operation dispatch
for drift. Regenerate by dropping `--check`. The default test requires
Go with cgo, C, C++17 and Python 3.9+. It covers C ABI failures, C++ lifetime,
Python transfer consent, Drive offline reads, two-way Sync and shutdown during
pending write and Outbox decisions. Optional flags require their respective
toolchains. The TypeScript check uses `tsc` from PATH or the `TSC` environment
variable, loads a real Node addon and transfers text over pinned loopback.
Tests use temporary profiles. They do not enroll a Tailscale device.
