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

## Adaptive scheduling and network changes

`New` keeps the static policy. To opt in to live network updates, create a managed selector. Adaptation is independent and requires parallel mode and the sender's ACK hook.

```go
selector, err := routes.NewWithPolicy(peerID, true, routes.Policy{
    Adaptive: true,
    Networks: map[string]routes.Network{
        "lan":     {Available: true},
        "tailnet": {Available: true, Metered: true},
    },
}, paths...) // paths has exactly two entries named lan and tailnet
if err != nil {
    return err
}
cfg.Dial = selector.Dial
cfg.ValidateReuse = selector.ValidateReuse
cfg.OnBlockACK = selector.OnBlockACK
```

A nil network map explicitly treats all paths as available and free. Otherwise every path needs an entry. Use the zero value for an unavailable network and treat unknown cost as metered. Report the cost of the underlying connection, including for a tunnel. If both routes follow the same interface, classify both. The SDK cannot detect OS changes by itself. Hosts should bind sockets to the authorized network and recheck permissions in Dial and Validate.

An active metered path is excluded until the user authorizes it. The selector applies the same restriction to initial dials, failover, probes and connection reuse. The following calls illustrate separate host events.

```go
// User explicitly allows metered connections for this peer.
err = selector.SetAllowMetered(true)
// OS reports loss of Wi-Fi.
err = selector.SetNetwork("lan", routes.Network{})
// OS reports a trusted Wi-Fi network. Check authorization before enabling.
err = selector.SetNetwork("lan", routes.Network{Available: true})
// User withdraws permission. This also closes existing metered channels.
err = selector.SetAllowMetered(false)
```

Check each result before proceeding. An unknown path or a selector created with New returns ErrProtocol. Feed events in order. When replacing a network under an existing name, mark it unavailable before enabling the replacement. Revocation cancels dials and closes outstanding and pooled sockets outside the selector lock. Only the SDK chooses which operations can be retried. A chunk can resume on another eligible path while its original offer remains active. With no permitted path Dial returns net.ErrClosed. Normal retry limits and expiration still apply. The host can also call service.NotifyNetwork(false) to pause new queue work. These controls affect outgoing paths. Apply corresponding policy to listeners and any separate transports.

The ACK hook observes encoded payload bytes and time through the authenticated response, excluding local reads and pacing. The reply time includes receiver work. Stats reports ACKs, smoothed bytes per second and block latency. Only blocks of at least 64 KiB update the estimates. The selector weighs rate by path weight, current socket count and latency. It responds more quickly to sharp drops. At a successful block boundary it can omit pooling a channel when another eligible path scores over 25% higher. This moves the next dial without interrupting the acknowledged request. Idle paths get another opportunity after 32–256 qualifying samples depending on relative speed. Probes carry real traffic and can increase latency.

## Delayed connection racing

Set `RaceDelay: 150 * time.Millisecond` in `routes.Policy` to let a slow dial
overlap a second connection attempt. Choose a delay below the two-second
path deadline. Zero preserves sequential dialing. This works independently
of parallel mode and adaptive scheduling.

Each Dial has at most two attempts in flight and tries each path at most
once. An immediate network failure allows immediate fallback. Speculative
attempts skip metered paths, even when allowed for ordinary dialing, and
paths in backoff. Racing can increase socket use and reveal connection
attempts to another authorized network. Leave it disabled when conserving
power or minimizing connections.

The selector cancels outstanding attempts once a connection succeeds and
waits for all started adapters to return. Every adapter must promptly honor
cancellation. Use explicit SDK authorization errors for access denials.
A policy failure from either adapter vetoes the result, including a denial
wrapped with a cancellation error. Losing sockets are closed. Cancellation
by the winner carries no failure penalty. Only the selected connection
proceeds to SDK authentication and transfer.

Measure dial latency with a stalled primary and an immediate in-memory
backup using `go test ./transport/routes -run '^$' -bench BenchmarkRaceDelay -benchtime=3x`.
This excludes the SDK handshake and payload transfer.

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
- The selector supports one to eight paths. In primary mode pass false to New. Equal-health paths follow declaration order. Static parallel mode distributes new connections according to (active connections + 1) / weight, using declaration order for ties. Weights range from 1 to 1000, with zero selecting 1.
- The scheduling unit is a connection. A pooled socket always stays on its original path until it closes. With one lane, an asymmetric weight or a short transfer, one path can carry the whole file. Paths sharing a physical interface also share its capacity.
- A failed network dial may try another path. A protocol, authorization, permission or cancellation error stops that dial, including when wrapped in a network error. A broken established socket is reported when closed. The selector never replays requests. The SDK can retry a safe block on a new connection. A failed offer or one-pass stream may need user review.
- A failure wave deprioritizes that path for 1, 2, 4, 8, 16 or 32 seconds. If all paths are cooling down, the earliest retry is preferred without a blocking sleep. A new connection must receive data before clearing prior failures. Earlier connections cannot clear a later failure. Stats exposes current reservations, attempts, failure waves, dial latency and the cooldown deadline. Dial latency excludes TLS, disk and request service time.

## End-to-end test

```sh
GOMAXPROCS=1 go test -race ./transport/routes -count=10
go test ./transport/routes -run TestMultipathTransfer -v
```

The [test](../transport/routes/transfer_test.go) transfers 24 MiB plus ten bytes over two real TCP listeners joined by routes.Merge on loopback with a single receiver, mTLS and connection reuse. Both paths must carry body traffic. A TCP reset interrupts the second bulk request on the primary route and that listener closes. The transfer continues on the remaining path after one acceptance. The test compares SHA-256 of the completed file with the source, checks retry counters and verifies that all connections are released. A separate run rotates the sender's expected pin during reuse and requires ErrUntrusted.

The OS withdrawal case stalls a socket write until close. SetNetwork withdraws that path while the TCP listener is still available. The test checks continued delivery via the other authenticated listener and verifies the digest. TestAdaptiveRebalance models one reused lane and two links swapping between 100 and 5 Mbit/s. It checks at least 90 Mbit/s on each stable segment including the simulated cost of occasional probes.

This is a deterministic failover test. It does not measure throughput across independent Wi-Fi, Tailscale or USB networks.

## Optional planning

Pass a Planner to NewWithPolicy with parallel and Adaptive enabled. Keep
OnBlockACK and ValidateReuse wired to this selector. Existing selectors do
not opt in. Each selector serves a single peer in a single trusted profile.

```go
policy := routes.Policy{
    Adaptive: true, RaceDelay: 150 * time.Millisecond,
    Networks: map[string]routes.Network{
        "lan": {Available: true},
        "tunnel": {Available: true},
        "cell": {Available: true, Metered: true},
    },
    Planner: &routes.Planner{
        Groups: map[string]string{"lan": "wifi", "tunnel": "wifi"},
        WriteStall: 15 * time.Second, MeteredBytes: 32 << 20,
    },
}
```

The example keeps cellular disabled until the host explicitly allows it.
Hosts supply physical groups. The scheduler accounts for active connections
in the same group and counts its fastest sampled route once in Forecast.
This is a heuristic. Report the aggregate outstanding logical byte count
with SetRemaining to favor predicted completion time for the last 8 MiB.
Clear the hint with zero when the workload changes. Without samples Forecast
returns Known=false. Remember and Restore carry only short-lived performance
hints using a host scope token. Rotate it when profiles or interfaces change.
Never transfer history between users.

WriteStall closes a blocked output connection after 1–60 seconds. It does
not time idle sockets or consent and never authorizes request replay. Zero
disables this timer. MeteredBytes limits the outbound bytes passed through
metered sockets for this selector's lifetime. Zero means unlimited. The
budget excludes downloads and lower-layer overhead. A write that exceeds
the remaining credit is rejected. Recreating a selector resets counters.
This is unsuitable as a carrier billing limit. Route withdrawal remains
the host's responsibility.
