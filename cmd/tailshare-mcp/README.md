# TailShare MCP stdio proxy

Build this optional Go module from the repository root. Add .exe to the
output paths on Windows.

```sh
go -C cmd/tailshare-mcp build -o ../../dist/tailshare-mcp .
go -C cmd/tailshare-mcp build -o ../../dist/mcp-example ./example
./dist/mcp-example "$PWD/dist/tailshare-mcp"
```

The example prints a temporary MCP client configuration. Use it with one
client for a maximum of ten minutes. It only grants `sdk.resources_v1`.
Press Ctrl+C to remove the temporary identities and stop the socket.
The example uses a disposable profile with device traffic disabled.
[Integration tests](main_test.go) exercise a real child process.

For production, integrate the [agent package](../../agent) into a daemon
host first. Desktop users who start a temporary MCP session can extract the proxy next
to the Go desktop backend, or edit the generated JSON to point at the
absolute path of a separately installed proxy. Prefer the latter for signed
application bundles and read-only installations. Do not copy the temporary
identity or save the temporary profile as a permanent configuration. Example client settings for a provisioned host follow.

```json
{
  "mcpServers": {
    "tailshare": {
      "command": "/absolute/path/tailshare-mcp",
      "args": [
        "--endpoint", "/private/profile/agent.sock",
        "--identity", "/private/agents/assistant.pem",
        "--server-pin", "replace-with-verified-64-hex-local-server-fingerprint"
      ]
    }
  }
}
```

Use a profile token for Windows named pipes. On Unix provide an absolute
socket path inside an owned 0700 directory and an owned private PEM
(0600 or stricter). On Windows the host must set owner-only ACLs on the
directory and key. The proxy does not inspect Windows key ACLs. The PEM
contains a dedicated agent certificate and private key together. No key is
generated on connection and no enrollment is automatic. Never pass private
key material on the command line. The agent key must be inaccessible to
other untrusted clients. Same-user processes able to read it can impersonate
the client. Use separate OS identities or a sandbox when that matters.

The client uses [local IPC](../../docs/local-ipc.md) and the dedicated
`tailshare-agent/1` ALPN. There is no fallback to Control, Observe, TCP
or HTTP. Only [MCP frames](../../mcp) go to stdout. Exit on EOF cancels
the session. Keep stdin open while waiting for results. A second agent
connection using the same identity is denied.

Distribute the [BSD license](../../LICENSES/BSD-3-Clause.txt) and
[transport notices](../../transport/local/NOTICE) with binary copies.
