# Optional routing for one authenticated peer

[transport/routes](../transport/routes) selects an outgoing connection for an SDK engine. Hosts provide explicit, authorized paths. The host chooses and opens the listeners. This package never discovers LANs or changes OS routes.

## Integration

Use a selector scoped to **one profile and one stable peer ID**. Every path must reach the same remote Engine with the same pinned certificate. The receiver must identify the sender as the same stable peer on each path. One way to achieve this is to merge accepted connections from two listeners into the single listener consumed by Engine.Serve. Two independent engines sharing a certificate do not share pending offers, consent or receipts.

```go
selector, err := routes.New(peerID, true,
    routes.Path{Name: "lan", Dial: dialLAN, Validate: checkLAN},
    routes.Path{Name: "tailnet", Dial: dialTailnet, Validate: checkTailnet},
)
if err != nil {
    return err
}
cfg.Dial = selector.Dial
cfg.ValidateReuse = selector.ValidateReuse
cfg.OnRoute = func(peer string, raw net.Conn, outgoing bool) {
    if outgoing {
        observeRoute(peer, selector.Name(raw))
    }
}
```

This example binds the engine's outgoing requests to one peer. For multiple peers, dispatch all three hooks through the same map of selectors. Reject any unknown peer. Keep callbacks brief. An adapter receives the original path connection in Validate. The engine's OnRoute callback receives the selector wrapper. Neither callback may retain, read or write the connection.

## Receiver

Use routes.Merge with one to eight distinct host-approved listeners. It starts one accept loop per listener. The original connections pass through unchanged, so Identify can inspect LocalAddr and RemoteAddr and apply the correct policy to each path. Verify the stable peer identity on both paths before enabling this mode.

```go
incoming, err := routes.Merge(lanListener, tailnetListener)
if err != nil {
    // The host still owns both listeners on a configuration error.
    lanListener.Close()
    tailnetListener.Close()
    return err
}
return engine.Serve(incoming)
```

On success Merge owns the input listeners. Engine.Close closes the merged listener when Serve is running. If the host decides against calling Serve, close incoming directly. Closing it interrupts pending Accept calls, closes accepted connections still waiting for handoff and waits for the accept loops. Once Accept has returned a connection the caller owns it. Addr reports the first listener's address only. Use connection addresses for policy.

An Accept error retires that path. The other paths continue serving. If all paths fail, Accept returns a joined error that supports errors.Is. A host that needs to retry temporary accept failures should handle them inside the relevant listener adapter. Each listener's Close must unblock Accept. Removing a listener alone leaves existing connections open. To revoke access, update the host's trust or authorization checks and close the affected connections.

## Policy and limits

- Each path must check the active profile and network policy on every dial and reuse. Dial must honor its context, with a per-path timeout of at most two seconds. A missing Validate disables reuse for that path. Return net.ErrClosed only for a retired transport. Use explicit SDK policy errors for denied access.
- The SDK still verifies both identities and the expected peer pin. Changing a pin fails the operation. Neither a grant nor a transfer key is inferred from a route name. On profile changes cancel old work, retire the old engine and rebuild the selectors.
- The selector supports one to eight paths. In primary mode pass false to New. Equal-health paths follow declaration order. Parallel mode distributes new connections according to (active connections + 1) / weight, using declaration order for ties. Weights range from 1 to 1000, with zero selecting 1.
- The scheduling unit is a connection. Existing pooled connections stay on their original path. With one lane, an asymmetric weight or a short transfer, one path can carry the whole file. Paths sharing a physical interface also share its capacity.
- A failed network dial may try another path. A protocol, authorization, permission or cancellation error stops that dial, including when wrapped in a network error. A broken established socket is reported when closed. The selector never replays requests. The SDK can retry a safe block on a new connection. A failed offer or one-pass stream may need user review.
- A failure wave deprioritizes that path for 1, 2, 4, 8, 16 or 32 seconds. If all paths are cooling down, the earliest retry is preferred without a blocking sleep. A new connection must receive data before clearing prior failures. Earlier connections cannot clear a later failure. Stats exposes current reservations, attempts, failure waves, dial latency and the cooldown deadline. Dial latency excludes TLS, disk and request service time.

## End-to-end test

```sh
GOMAXPROCS=1 go test -race ./transport/routes -count=10
go test ./transport/routes -run TestMultipathTransfer -v
```

The [test](../transport/routes/transfer_test.go) transfers 24 MiB plus ten bytes over two real TCP listeners joined by routes.Merge on loopback with a single receiver, mTLS and connection reuse. Both paths must carry body traffic. A TCP reset interrupts the second bulk request on the primary route and that listener closes. The transfer continues on the remaining path after one acceptance. The test compares SHA-256 of the completed file with the source, checks retry counters and verifies that all connections are released. A separate run rotates the sender's expected pin during reuse and requires ErrUntrusted.

This is a deterministic failover test. It does not measure throughput across independent Wi-Fi, Tailscale or USB networks.
