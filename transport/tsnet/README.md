# Optional embedded Tailscale node

[tsnet](https://tailscale.com/kb/1244/tsnet) runs a separate userspace node for this application. It has its own Tailscale machine identity and consumes memory, disk, CPU and network resources. Use the existing host's network in TailSocks or the installed Tailscale service for the standard desktop client. This module has no effect on those clients or the default embedded library. Importing the module never starts a node.

## Build from the repository root

Use Go 1.27.5 or later. Building the shared library requires Python 3 and cgo with the target C toolchain. The tsnet module deliberately refuses to open when built without `ts_omit_logtail`, to avoid enabling upstream log uploads. The full build uses a temporary Go workspace and overlay. It leaves the Lite dependency graph intact.

```sh
go -C transport/tsnet build -trimpath -tags ts_omit_logtail -ldflags '-s -w' -o ./tailshare-tsnet ./cmd/tailshare-tsnet
python3 transport/tsnet/full.py --test ./libtailshare_engine.so
```

Choose the appropriate destination suffix on Windows or macOS. Add `--quic` only if you also need the [AGPL-licensed QUIC adapter](../../LICENSING.md) for ordinary profiles. QUIC and explicit alternate routes are rejected for a profile using the embedded overlay. This prevents accidental UDP or alternate-route traffic through the host network. Each node uses a separate directory and only accepts a listener bound to its own overlay IP. TCP transfers require both the stable Tailscale node ID and a pinned TailShare certificate. The SDK's ACL and user consent still apply.

## Standalone CLI

Use a dedicated local directory owned by the current user, inaccessible to other users. On Windows choose an NTFS directory with a private DACL. On Unix create the directory with mode 0700. On first enrollment, open the private URL shown in the terminal. Do not copy the URL into logs. Interactive login requires a terminal on stderr.

```sh
cd transport/tsnet
profile="$HOME/.tailshare-test"
./tailshare-tsnet login --profile "$profile" --hostname workstation
./tailshare-tsnet status --profile "$profile"
./tailshare-tsnet peers --profile "$profile"
```

For unattended registration, place a one-off [node auth key](https://tailscale.com/kb/1085/auth-keys) in the private regular file `$profile/tsnet.auth` (0600, single link). Use `login --profile "$profile" --auth-key-file "$profile/tsnet.auth"`. The file is never consumed implicitly or deleted by the CLI. Remove it yourself after enrollment. Do not supply API tokens, OAuth client secrets or account passwords. The adapter rejects ambient Tailscale enrollment variables, including TS_AUTHKEY, TS_AUTH_KEY, TS_CLIENT_SECRET and TS_CONTROL_URL. Keep the host environment stable during startup. The profile stores a persistent machine identity. To use an ephemeral node, pass `--ephemeral` and the explicit auth file directly to a transfer command. The Tailscale state then lives in memory. TailShare's local identity and any received files remain on disk.

Use `--control-url https://control.example.org --allow-custom-control` on every invocation to target a trusted custom controller. Only HTTPS origins are allowed. The state directory is scoped to the controller. Custom servers receive the enrollment credential, so provision the credential for that same server. Interactive login URLs must match that exact origin. Third-party login redirects and Headscale versions require separate validation.

Exchange both stable IDs and TailShare certificate pins from `status` over a trusted channel. Peer listings only discover nodes. Run one command on each computer, starting the receiver first. Each command owns its profile for its lifetime. Starting or closing the CLI brings this separate node online or offline.

```sh
./tailshare-tsnet receive --profile "$profile" --peer "$SENDER_ID" --pin "$SENDER_PIN"
./tailshare-tsnet send --profile "$profile" --peer "$RECEIVER_ID" --pin "$RECEIVER_PIN" --file "$HOME/report.pdf"
```

The receiver asks for `yes` on stdin for one file. It writes the resulting path as JSON to stdout and allows three seconds for the sender's final receipt query. The sender reports success via exit code. The built-in policy allows one peer, one direction, and file/image payloads only. Defaults are port 28116, four streams and 8 GiB inbox limit. Set `--port` and `--quota` (bytes) explicitly to override. The CLI intentionally refuses files under its private profile, links and special files. Keep private data outside any shared or synchronized tree.

## Native library

All [embedded ABI wrappers](../../docs/embedded.md) share the same protocol. Check `capabilities.data.tsnet_build` first. Lite rejects an explicit embedded-mode request. Interactive enrollment uses a temporary engine with just the profile, no listener and no peers. Call once, then poll status while pending.

```json
{"op":"network_login","hostname":"workstation"}
{"op":"network_status"}
```

The second call returns `data.pending`, an optional sensitive `data.login_url` and, on success, `data.ready=true` plus `data.self` with `id` and `ips`. Display the URL only to the local user and discard it immediately. Enrollment expires after two minutes. Closing the engine cancels the attempt. Close and reopen the same profile to use the overlay. For noninteractive registration include `auth_key_file` with the exact absolute path to the profile's tsnet.auth file in the network object. Subsequent opens need no key. The startup deadline is 60 seconds. Use a worker thread.

```json
{
  "profile": "/absolute/private/workstation",
  "network": {"mode": "tsnet", "hostname": "workstation"},
  "listen": "100.64.0.10:28116",
  "peers": [{
    "id": "REPLACE_WITH_STABLE_NODE_ID",
    "address": "100.64.0.11:28116",
    "pin": "REPLACE_WITH_VERIFIED_TAILSHARE_SHA256"
  }]
}
```

Use the actual assigned local and remote addresses. The first open can omit listen and peers to inspect `network_status` and the local TailShare pin from `status`. The tailnet peer list is private by default. With explicit user approval, set `network.list_peers=true` to enable `{"op":"network_peers","offset":0}`. Each page holds up to 64 records. Reading the list never installs a pin or an ACL rule. Network options also include `ephemeral`, `control_url`, and `allow_custom_control`. For an enrolled custom profile retain both controller fields on the login request and on each network open. No automatic external fallback exists. In Go use `Open`, `Node.Self`, `Node.Status`, `Node.Dial`, `Node.Listen` and `Node.Identify`. The host is responsible for closing the node, passing the existing TailShare peer pins and ACL to its engine, and checking identity again when reusing connections. See the [standalone command](cmd/tailshare-tsnet/main.go).

## Isolated verification

Linux with iproute2 and unprivileged user and network namespaces enabled. No real account, keys, public controller or host network are used. Build first, then run the test binary inside a new network namespace. The C test creates a disconnected dummy interface there so the production link monitor considers the test network active. The only TLS trust change is temporary in a child process.

```sh
go -C transport/tsnet test -race -tags ts_omit_logtail ./...
TAILSHARE_TSNET_TEST_LIB="$PWD/libtailshare_engine.so" \
TAILSHARE_TSNET_TEST_CLI="$PWD/transport/tsnet/tailshare-tsnet" \
sh transport/tsnet/check-isolated.sh
```

Without the library variable only the Go nodes are exercised. With both variables the fixture additionally verifies auth-file enrollment, reopening without keys, actual C/Python mTLS delivery, interactive enrollment against a test HTTPS controller, and a byte-for-byte CLI transfer. The host test harness uses the race detector. The separately built C shared library and CLI are ordinary production builds.

## Full release archive

Build the library and CLI in the same checkout with the same Go toolchain and target.
Keep the generated C header next to the library. From the repository root on Linux run

```sh
mkdir -p dist/full
go -C transport/tsnet build -trimpath -tags ts_omit_logtail -ldflags '-s -w' -o "$PWD/dist/full/tailshare-tsnet" ./cmd/tailshare-tsnet
python3 transport/tsnet/full.py --test dist/full/libtailshare_engine.so
python3 installer/package_full.py dist/full/libtailshare_engine.so dist/full/tailshare-tsnet dist/full/TailShare-Full.zip
```

The archive includes both binaries, C headers, SDK terms and documentation, Go runtime terms,
and a separate inventory with notices for the module versions linked into the two binaries.
Use trusted local build outputs and a clean, verified Go module cache. Review notices for
native toolchains and any linked system libraries separately. The packager rejects the
optional QUIC variant. Keep the Lite desktop notices unchanged.
Run `sh .github/scripts/check-full.sh` for vulnerability checks and a temporary packaging test.
