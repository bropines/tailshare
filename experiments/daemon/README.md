# Local daemon integration test

This is a separate Go module using the local SDK and
[local transport](../../docs/local-ipc.md). Run from this directory on
Linux, macOS or Windows.

```sh
go mod verify
go test -run '^TestLocalDaemon$' -count=5 -v .
go test -race -run '^TestLocalDaemon$' -count=5 .
```

The race build needs a supported host toolchain. The plain test needs only
Go. Use a short temporary directory path on Unix.

The test process owns a real daemon.Service.ListenIPC endpoint. Each client
runs in a separate process by re-executing the test binary. TestClientProcess
is an internal helper, skipped when invoked without the fixture arguments.

1. An unknown certificate reaches the OS endpoint and is denied by mutual TLS.
2. A pinned controller authenticates, checks the inbox quota over NDJSON and
   holds its connection.
3. Another authorized controller is denied while the first is attached.
4. The first client exits. The second can now attach and read the quota.
5. The daemon revokes the second identity and denies it on the next attempt.
   The first identity can still reconnect.
6. Cancellation stops the listener and releases the Unix socket path.

All identities and files are ephemeral. No installed daemon, production
profile, Tailscale, network listener or elevated access is required.
