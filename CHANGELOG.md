# TailShare changelog

## 1.0.0-rc.2 · SDK candidate

- Extend [embedded ABI v1](docs/embedded-rc2.md) with local ACLs, resource controls, streams, bundles, Partial v2, durable jobs, route policy, diagnostics and scoped extension grants. Add [Drive and scheduled sync](docs/embedded-drive.md) with independent approval.
- Add an optional [userspace Tailscale adapter](transport/tsnet/) and separate Full builds. The default engine has no Tailscale node.
- Reject hard-linked sync sources and protect private profile data from selection.
- Reuse reply buffers in seven bindings, expose Drive timeouts and preserve the write digest after a lost acknowledgement through typed raw replies.
- Stage only missing bytes on verified sync resume and check Drive write conflicts after consent before accepting payloads.
- Package Full SDK dependency notices from both binaries and scan the build with govulncheck.

## 1.0.0-rc.1 · SDK release candidate

Optional conditional Drive writes with separate ACLs and Partial v2 resume, timestamped catalogs and profile cache quotas, two-way daemon sync plans with optional Partial v2 resume, conflict preservation and IPC controls, and a separate LocalSend HTTPS adapter. [Test matrix](docs/sdk-one-test-plan.ru.md).

- Check backup quotas before local approval, retain independent history limits, and support explicit local backup deletion. Resolve conflict names symmetrically and retry busy sync invitations before exchanging manifests.
- Bind LocalSend writes to the approved inbox and cap upload sessions at eight hours.

## 1.0.0-beta.1 · 2026-12-30

- Add opt-in [Extensions](extensions/README.md), per-principal JSON grants and a separate [MCP stdio adapter](cmd/tailshare-mcp/README.md). No desktop installer registers an AI agent.
- Add [session-scoped desktop MCP controls](docs/mcp-desktop.md) for Windows, GNOME and macOS. Sending, receiving and managing transfers have independent grants. Each action requires native approval and file selection stays local.
- Wait for active chunk receivers to save recovery information when closing an engine.

- Add [embedded engine bindings](docs/embedded.md) and a [TypeScript IPC client](bindings/c/typescript/README.md).
- Add optional daemon snapshots and resumable event subscriptions, resource presets and explicit memory pressure signals.
- Reuse verified Drive extents in a [peer-scoped store](docs/cas.md). Add optional route grouping, timing forecasts, metered send limits and write stall handling.
- Add [doctor](docs/sdk-contract.md), API compatibility checks, versioned outbox updates and crash recovery tests.

- Add opt-in staggered route dialing and bounded QUIC receive windows. Existing connections and default transport settings stay unchanged.
- Coordinate outbox and receipt transactions per directory. Reuse validated queue snapshots after rechecking the file contents.
- Building the SDK and its companion Go modules now requires Go 1.27.5 or later. Unix inboxes must deny write access to group and other users.
- Keep the daemon running across clock changes and lost job claims. Reserve room for control sessions and evict completed history before dropping offers.
- Limit relay connections and concurrent transfers. Bound Drive cache reads and reuse smaller buffers for adaptive file transfers.
- Flush delivery journals before notifying the host, retry transient disconnects before an offer and preserve healthy routes after clean connection shutdown.
- Unmount stale Windows Drive projections and run file dialogs outside the render loop. Improve handling of client event backlogs and helper shutdown.

- Add optional outbox ownership, IPC feature discovery and durable operation IDs for queue admission.
- Add adaptive path weights, network withdrawal and metered path controls. Receivers can opt into coarse concurrency hints on authenticated block acknowledgements.
- Extend BSD-3-Clause to the daemon library, IPC including local transports, Multipath routing and the C IPC client ABI. See [component boundaries](LICENSE).
- Add opt-in read-only Drive catalogs, bounded block caching, offline pins and desktop browsing.
- Add two-way folder exchange with explicit deletion policy, local history and conflict copies.
- Add optional local projection adapters, separate encrypted relay, delivery queues and transport controls. See [feature status](docs/one.md).

## [v0.3.7](https://github.com/bropines/tailshare/releases/tag/v0.3.7)

- Offer individual files and images before reading the entire source. Compute SHA-256 during transmission and verify the complete file before publication. Batches keep the existing manifest.
- Fall back to pre-hashing on an explicit unsupported-path response from v0.3.6. Expose the hashing phase to desktop clients and the CLI.
- Add SendOpenFilePrehashed, Config.DisableFastFiles and the CLI flag --prehash.

## [v0.3.6](https://github.com/bropines/tailshare/releases/tag/v0.3.6)

- Add opt-in Auto routing for paired desktop clients. Verify local endpoints over mutual TLS and keep the Tailscale listener available for chunk retries.
- Remember one approved Windows network per TailShare profile. GNOME and macOS use session-only approval.
- Show the available paths and the last request route. Older clients and TailSocks continue to use Tailscale or separately paired manual LAN.

## [v0.3.5](https://github.com/bropines/tailshare/releases/tag/v0.3.5)

- Align the transfer limit fields and startup panel. Create or refresh the Start menu shortcut in Settings and independently choose whether it launches in the tray. Include a multi-size icon.
- Repeating the Windows one-line install now verifies the installed files and skips Setup when they match, including while TailShare runs in the tray.
- The one-line upgrade waits for the installed client to exit. Unattended `-Silent` runs fail promptly. Setup reports locked files and occupied folders separately.

## [v0.3.4](https://github.com/bropines/tailshare/releases/tag/v0.3.4)

- Clicking a paired device in the Windows context menu now sends the selection immediately in the background. The receiver still approves the transfer.
- Choose a recipient in a single review dialog with clearer spacing, attachment names and folder warnings.
- Follow quick sends in one Windows notification and check progress in the tray.
- Embed the TailShare icon in Windows executables for Explorer and Send To. Include the reviewed notices archive for offline packaging.

## [v0.3.3](https://github.com/bropines/tailshare/releases/tag/v0.3.3)

- Designate the SDK under BSD-3-Clause, explicitly covering v0.3.0 through v0.3.2. Set AGPL-3.0-only for the current client tree. Document notices, component scope and release checks.
- Choose a paired recipient or open pairing from the Windows file and folder context menu. Sending still needs confirmation.
- Use native Windows tray menu rendering and an integrated window header. Migrate unblurred glass preferences to acrylic.

## [v0.3.2](https://github.com/bropines/tailshare/releases/tag/v0.3.2)

Windows portable stores data alongside the executables. Added optional startup in the tray, themed menus and silent PowerShell installation.

## [v0.3.1](https://github.com/bropines/tailshare/releases/tag/v0.3.1)

English and Russian desktop and web interfaces. Added a Windows ZIP using the installed profile.

## [v0.3.0](https://github.com/bropines/tailshare/releases/tag/v0.3.0)

Desktop packages, SDK and installation instructions. See the [SDK grant](LICENSE) for reuse of this version.
