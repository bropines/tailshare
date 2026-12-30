# Optional host extensions

The application registers trusted Go functions and grants individual operations to already authenticated principals. This package has no network listener, persistent policy, dynamic code loader or default capabilities. Use one registry per profile. A daemon can bind an authenticated IPC client certificate fingerprint as the principal.

```go
reg := extensions.New(nil)
err := reg.Register(extensions.Capability{
    ID: "app.status", Version: 1, Permission: "status.read",
    Description: "Check application readiness", Kind: extensions.Provider,
    Handler: func(ctx context.Context, req extensions.Request) (json.RawMessage, error) {
        return json.RawMessage(`{"ready":true}`), nil
    },
})
if err != nil { return err }
if err := reg.Grant(approvedPin, "app.status", 1, "status.read"); err != nil {
    return err
}
backend := reg.Bind(authenticatedPin)
result, err := backend.Call(ctx, "app.status", 1, json.RawMessage(`{}`))
```

The host obtains `approvedPin` from trusted local configuration and `authenticatedPin` from its authenticated transport. A claimed identity in a tool request has no authority. The host must authorize the actual target inside the handler, including device, account, path and size. Prefer short-lived picker handles over filesystem paths. Avoid exposing shell execution, authentication material, arbitrary URLs or raw filesystem access. Treat results as untrusted data.

## Permissions and lifecycle

* `Grant` requires an exact principal, ID, version and registered permission. Each version requires a new grant. Registration is immutable. Use a new version for a different operation. Principals are case-sensitive ASCII letters, digits, dot, underscore or dash, 1–128 bytes. IDs and permissions start with a lowercase ASCII letter and allow lowercase letters, digits, dot, underscore or dash through 64 bytes.
* `Provider` reads data. Set `Sensitive: true` for private reads. Every `Action` and every sensitive call requires a fresh, positive local consent callback supplied to `New`. Without it these operations are hidden and denied. Display the authenticated principal, operation, version and resolved arguments in trusted UI. Consent receives an independent copy of the arguments.
* Bind after granting. `RevokeGrant` cancels matching calls. `Revoke` removes the principal and permanently invalidates its existing bindings. A new binding is required after removing the last grant. Close the transport on profile logout. Revoke cancels contexts and suppresses late replies. It cannot undo completed effects. Handlers should check context and resource permissions immediately before performing an operation.
* `Event` uses no handler or custom fields. Send updates with `reg.Publish(principal, id, version, payload)`. Each grant retains its own latest object, discarding earlier updates. A first call with `{}` returns the current cursor and, if available, the latest event. A subsequent call with `{"cursor":1,"waitSeconds":10}` returns a new cursor and event on change or just the current cursor on timeout. The wait limit is 15 seconds. Reset the cursor after re-granting. Publishers should stop producing events for a revoked principal.

## Bounds

A registry admits 64 capabilities, 64 principals and 16 concurrent calls, up to four per principal. A call context lasts at most 25 seconds. Consent and handler callbacks run synchronously and must return promptly on cancellation. A non-cooperative callback retains its slot. Host code controls authorization and rate limits on expensive resources.

Each call uses a JSON object of at most 2048 bytes. Input fields are flat and declared in `Fields`, up to 16. Use `Field{Type: "string", Required: true}`, `boolean` or `integer`. Values in `Request.Arguments` are Go strings, bools and int64 in the JSON safe integer range. Control characters, Unicode format characters, duplicate keys and unknown keys are rejected. Return a JSON object of at most 2048 bytes after escaping, or 1984 bytes for event data. Errors expose only cancellation, timeout or stable extension error categories. Transfer larger data through host-authorized file operations.

## Optional startup ACL

Register the available capabilities first. As an alternative to explicit startup calls to `Grant`, read a trusted local file with a bounded reader and call `LoadACL` before binding any clients.

```json
{
  "version": 1,
  "default": "deny",
  "grants": [
    {
      "principal": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      "id": "app.status",
      "version": 1,
      "permission": "status.read"
    }
  ]
}
```

Replace the example principal with the approved agent's IPC certificate fingerprint. Configure authentication separately. The document cannot register handlers, assign a daemon role or bypass consent.

```go
data, err := io.ReadAll(io.LimitReader(policyFile, extensions.MaxACLBytes+1))
if err != nil { return err }
if err := reg.LoadACL(data); err != nil { return err }
```

The registry accepts one startup document, at most 128 KiB and 512 grants. Empty grants deny everyone. All fields are required. Duplicate keys, repeated grants, unknown fields, wildcards, unregistered operations and permission mismatches reject the entire document. On failure, stop startup or retry with corrected data. Successful loading, even of an empty policy, seals the loader. Later calls to `Grant` and `Revoke` still work. For a replacement policy, build a new registry and close old sessions.
