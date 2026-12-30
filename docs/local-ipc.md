# Local IPC transport

`github.com/bropines/tailshare/transport/local` is an optional Go module.
It supplies a same-user listener to `daemon.Service.ListenIPC` and a
client connection to `daemon.Authenticate`. The core SDK has no new dependency on the adapter.
There is no TCP fallback.

Always require mutual TLS on top of the stream. OS ownership alone does not
distinguish applications in one account. Use a separate IPC server identity
and separately pinned IPC clients in `daemon.Access`. Never reuse transfer
certificates or grant local control to a paired device. Keep privileged
operations scoped to the controller, require normal consent and close sessions
on revocation or a profile switch.

## Host contract

- Linux and macOS take an absolute, clean, short socket path such as
  `/run/user/1000/tailshare/control.sock`. Create a dedicated directory
  with mode 0700 owned by the effective user first. Avoid user-controlled
  ancestors and shared folders. The transport checks the resolved directory
  chain and refuses an unsafe location. On macOS keep the resolved path short,
  accounting for system aliases such as `/var`.
- Windows takes an opaque profile token such as `default`. Use 1 to 64 ASCII
  letters, digits, underscores or hyphens. The transport derives a local named
  pipe from the process user SID and a hash of the token. Do not pass an
  arbitrary pipe path or a network location.
- Use one listener per profile. Reject invalid configurations and surface bind
  errors to the operator. Do not start a network listener as a workaround.

```go
// Server startup. Configure daemon.Access before calling ListenIPC.
listener, err := local.NewListener(endpoint)
if err != nil {
    return err
}
// ListenIPC takes ownership and closes the listener on shutdown.
return service.ListenIPC(ctx, listener)
```

```go
// Client startup. Supply a context with a timeout.
raw, err := local.Dial(ctx, endpoint)
if err != nil {
    return err
}
secure, err := daemon.Authenticate(ctx, raw, clientIdentity, serverPin)
if err != nil {
    raw.Close()
    return err
}
defer secure.Close()
// Exchange bounded NDJSON through secure. Never write commands to raw.
```

ListenIPC bounds the listener to 32 simultaneous handlers. ServeIPC allows
up to 16 concurrent TLS handshakes separately from authenticated sessions.
A verified controller can replace a lone observer in exclusive mode. With
AllowObservers, 15 slots are available to observers, at most two per
certificate, leaving one slot for the controller. A busy handshake pool can
still delay any new connection until a handshake completes or times out. Cancel the parent context or close
the service to stop accepting clients and close their streams. For a manually
managed accept loop, apply a concurrency limit and call ServeIPC on each
accepted stream. Use a single private endpoint per profile.

## Endpoint ownership and cleanup

Unix sockets use mode 0600. Both sides check peer credentials using
SO_PEERCRED on Linux or LOCAL_PEERCRED on macOS. Listening never removes
an existing path, including a stale socket. Normal shutdown unlinks only
the original socket if its inode still matches. After a crash, confirm the
previous process has stopped and inspect the path before manually removing
its stale socket. Keep the directory private for the listener's entire
lifetime. No path-based cleanup can be made safe against a malicious writer
with the same user's directory access.

On Windows the protected DACL grants access only to the current process
user. Microsoft go-winio creates an exclusive first instance, rejects remote
clients and requests anonymous impersonation when dialing. Both endpoints
check the peer process token for the same SID and elevation level. Pipes
close with their last handles. Other platforms without a transport return
`errors.ErrUnsupported`.

## Validation

Run these in `transport/local` on each target system.

```sh
go mod verify
go vet ./...
go test -race ./...
```

The module uses `golang.org/x/sys` for operating system APIs and
`github.com/Microsoft/go-winio` for Windows named pipes. The SDK module
does not import either dependency through this adapter. Include applicable
third-party notices when distributing binaries.


Run the [process integration test](../experiments/daemon/README.md) from
`experiments/daemon` with `go test -run '^TestLocalDaemon$' -count=5 .`.
It starts a real daemon listener with isolated test keys and spawns independent
clients. It covers denial of an unknown identity, authorized access, exclusive
control, disconnect, reattachment, revocation and listener shutdown.
