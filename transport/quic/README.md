# Optional QUIC transport

This separate Go 1.26+ module uses quic-go v0.64.0 (MIT). The root SDK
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
