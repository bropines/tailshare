# Optional QUIC transport

This separate Go 1.27.5+ module uses quic-go v0.64.0 (MIT). The root SDK
has no QUIC dependency. Run `go test -race ./...` in this directory.
[The loopback example and integration test](quic_test.go) uses two real SDK
engines, explicit offer acceptance, a rejected server pin, session reuse
and TCP fallback through the same receiver.

## Wiring a host

Start from an existing TailShare config. Here `resolve` returns the currently
authorized UDP endpoint as a netip.AddrPort and `trustedPin` checks the
current profile's approved lowercase leaf SHA-256 fingerprints. Both must
be safe for concurrent calls.

```go
// import tq "github.com/bropines/tailshare/transport/quic"
pool := tq.NewPool(cfg.Certificate)
defer pool.Close()
tcpDial := cfg.Dial
cfg.Dial = func(ctx context.Context, id string) (net.Conn, error) {
    addr, err := resolve(ctx, id)
    if err != nil {
        return nil, err
    }
    return pool.Dial(ctx, id, addr, cfg.Pin(id), tcpDial)
}
engine, err := tailshare.New(cfg)
if err != nil {
    return err
}
defer engine.Close()
tcp, err := net.Listen("tcp", bind) // explicit approved interface and port
if err != nil {
    return err
}
listener, err := tq.Listen(tcp.Addr().String(), cfg.Certificate, trustedPin, tcp)
if err != nil {
    tcp.Close()
    return err
}
return engine.Serve(listener)
```

* Bind only approved addresses. Allow UDP alongside TCP. A SOCKS-only
  host without a permitted UDP route should keep its existing TCP dialer.
  The adapter uses OS UDP sockets and never proxies them through SOCKS.
* Keep the SDK's Identify and Pin callbacks. Identify must support both
  UDP and TCP remote addresses. The outer TLS handshake checks pinned
  self-signed leaves in both directions. Each stream still uses SDK mTLS,
  consent, limits and integrity checks. Revalidate profile and routing
  policy on every dial and in ValidateReuse if enabled.
* One pool per identity and profile. Close the pool and engine on logout
  or trust changes. Sessions are keyed by peer, address and pin, with a
  one-minute idle timeout. Give the pool a nil fallback for QUIC-only use.
* A two-second handshake timeout permits the original authorized TCP dialer
  for that route for 30 seconds. Pin errors, policy failures, caller
  cancellation and failures after a stream opens do not trigger replay.
  Keep the original SDK mTLS checks on TCP. There is no 0-RTT.
* Double TLS adds overhead. Benchmark on the intended network before
  enabling this transport. The loopback test measures correctness only.

## Optional receive windows

`Listen` and `NewPool` retain the quic-go defaults. To experiment on a
high-bandwidth path with a large round-trip time, replace either constructor
in the example above. Each side controls the data it receives. The listener
receives uploads and the pool receives replies, including Drive reads.

```go
windows := tq.ReceiveWindows{
    InitialStream: 1 << 20, MaxStream: 8 << 20,
    InitialConnection: 4 << 20, MaxConnection: 32 << 20,
}
pool, err := tq.NewPoolWithWindows(cfg.Certificate, windows)
if err != nil {
    return err
}
defer pool.Close()
// Later, once the authorized TCP listener is available
listener, err := tq.ListenWithWindows(tcp.Addr().String(), cfg.Certificate, trustedPin, tcp, windows)
if err != nil {
    tcp.Close()
    return err
}
```

All values are bytes. The all-zero struct preserves defaults. Otherwise set
all four values. An initial window must fit its maximum and each connection
window must cover the corresponding stream window. Invalid settings fail
before the listener binds UDP or takes ownership of TCP.

| Local receive credit | Default in quic-go v0.64.0 | Allowed custom range |
| --- | ---: | ---: |
| Initial per stream | 512 KiB | 64 KiB to 1 MiB |
| Maximum per stream | 6 MiB | Initial to 8 MiB |
| Initial per connection | 768 KiB | 64 KiB to 4 MiB |
| Maximum per connection | 15 MiB | Initial to 32 MiB |

A connection shares credit across all streams. Increasing credit can raise
memory use when a receiver falls behind. Budget for concurrent sessions
separately from SDK buffers. A listener can have 64 active QUIC connections.
At 32 MiB each that allows up to 2 GiB of aggregate receive credit before
other overhead. Use smaller values on constrained hosts. Changes apply when
constructing a new pool or listener. TCP fallback keeps its original settings.

### Compare locally

```sh
GOMAXPROCS=4 go test -run '^$' -bench '^BenchmarkReceiveWindows$' -benchmem -benchtime=1s -count=3 ./...
```

Each iteration opens 1, 8 or 32 streams on a warm pinned QUIC session over
loopback UDP. Each stream sends 4 MiB and waits for a one-byte reply.
`wide` uses the example above. The measurement excludes session setup, SDK
mTLS, hashing and disk I/O. Compare results on the target network before
changing defaults.

One Linux amd64 loopback run on an i5-14400F using the command above gave
these medians of three trials in MB/s. Wider windows had no consistent
advantage across concurrency levels.

| Streams | Default | Wide |
| ---: | ---: | ---: |
| 1 | 832.50 | 814.25 |
| 8 | 905.39 | 930.78 |
| 32 | 914.73 | 903.39 |
