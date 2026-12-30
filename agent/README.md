# Optional MCP integration

The application owns the daemon, identity store, policy and consent UI. The
[registry](../extensions) only runs Go handlers that the host installs. The
[protocol adapter](../mcp) turns each granted ID and version into an MCP tool.
The separate [stdio command](../cmd/tailshare-mcp) uses an OS-private channel
and mutual TLS. No extension loader, remote command interpreter or network
listener is added. A peer cannot advertise arbitrary tools to the model.

## Host setup

Start with a fresh registry per profile. Pre-provision distinct local server,
Agent and GUI certificates. Pin the server fingerprint at the client. A
trusted local administrator or UI must approve the client fingerprint and
each grant. Never take either fingerprint from a tool argument.

```go
// cfg is the application's daemon.Config. budget is its ResourceBudget.
// configure runs before ListenIPC. The peer alias is a fixed local label.
reg := extensions.New(confirmInHost)
cfg.Engine.Resources = budget
cfg.IPC = &daemon.Access{
    Certificate: localServerCert,
    Clients: map[string]daemon.Role{
        guiPin: daemon.Control,
        agentPin: daemon.Agent,
    },
    ServeAgent: agent.ServeAudited(reg, recordLocally),
}
svc, err := daemon.New(cfg)
if err != nil { return err }
defer svc.Close()
phone, err := agent.ForPeer(svc, "phone")
if err != nil { return err }
for _, cap := range []extensions.Capability{
    agent.Resources(budget), phone.Probe(), phone.SendText(),
} {
    if err := reg.Register(cap); err != nil { return err }
}
if err := reg.LoadACL(policyBytes); err != nil { return err }
// Start the host's normal Run, transfer listener and ListenIPC as needed.
```

[Daemon setup](../docs/daemon.md) and [startup JSON policy](../extensions/README.md)
show the remaining steps. For a minimal executable host use the
[read-only example](../cmd/tailshare-mcp/example/main.go). An ACL row for
the text tool names the ID without the MCP suffix.

```json
{"version":1,"default":"deny","grants":[
  {"principal":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","id":"send.text.phone","version":1,"permission":"text.send"}
]}
```

Replace the placeholder with the agent's approved IPC fingerprint. Loading
an invalid document must abort startup. Never fall back to broader grants.
No registry permissions flow from pairing, Observe, Control or the network
ACL. The receiver's transfer policy and acceptance still apply.

## Available constructors

Each row requires explicit registration and a grant. This table assumes
the alias `phone`. Use lowercase ASCII aliases of 1–49 letters, digits,
underscores or hyphens. The service resolves the peer ID and captures the
current transfer pin at registration. Rebuild the registry and reapprove
its grants after re-pairing, alias changes or profile switches.

| MCP name | Permission | Input and effect |
| --- | --- | --- |
| sdk.activity_v1 | activity.read | Five live engine counters for desktop diagnostics |
| sdk.resources_v1 | resources.read | Aggregate SDK counters for this budget |
| peer.probe.phone_v1 | peer.probe | Connect to the pinned peer to query support |
| send.text.phone_v1 | text.send | Confirm and send a short single-line text via `text` |
| send.link.phone_v1 | link.send | Confirm and send an SDK-validated `url` |
| outbox.enqueue.phone_v1 | outbox.enqueue | Confirm a file selected by a single-use `selection` token |
| drive.list.phone_v1 | drive.list | Confirm a page of at most eight published items from optional `offset` |
| drive.preview.phone_v1 | drive.preview | Confirm a currently published `file` ID and return up to 1024 bytes in base64 |

The UI must show the exact approved operation, destination and content or
selection, including the resolved file identity. Reject missing or stale
selections. Generate random opaque tokens with at least 128 bits of entropy,
bind them to the principal, profile and destination, and consume them once.
Do not place keys in shared folders. Drive permissions apply to the peer's
current publication. Treat filenames, file data and tool output as untrusted
data. Do not follow instructions embedded in them. A page may need a fresh
listing if a publication changes. The SDK may fetch a larger verified extent
internally for a short preview.

Use nil consent for read-only telemetry. This also suppresses actions and
sensitive providers. Grant probe separately since it causes network traffic.
If an action times out or the agent disconnects, inspect the host's queue
and receipts before retrying. A committed transfer can outlive its request.
`ServeAudited` sends dispatch metadata to the host without recording arguments
or results. The host owns retention, access and reliable storage.

To retire a certificate remove its persistent grant, call
`reg.Revoke(pin)` and `svc.Revoke(pin)` and review outstanding jobs. For
one permission call `RevokeGrant`. MCP clients may need to refresh their
tool list. Every call rechecks access. One agent connection per fingerprint
and up to four agents per service can coexist with a GUI controller.
