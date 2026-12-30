<div align="center">

# TailShare

**Send files, folders, photos, text and links between your devices.**

**English** · [Русский](README.ru.md)

[Download](https://github.com/bropines/tailshare/releases/latest) · [Install](docs/install.md) · [First transfer](#first-transfer) · [CLI](#command-line) · [Go SDK](#go-sdk)

</div>

**[Download 1.0.0-beta.1](https://github.com/bropines/tailshare/releases/tag/v1.0.0-beta.1)** · `go get github.com/bropines/tailshare@v1.0.0-beta.1`

[Development preview · opt-in features and commands](docs/one.md) · [Standalone Android preview](android/README.md) · [Device ACLs](docs/acl.md) · [MCP transfer controls](docs/mcp-desktop.md)

**Optional desktop MCP.** Windows, GNOME and macOS can share transfer counts with a trusted local client for one session. Grant sending, receiving and queue management separately. Each group exposes its list immediately. Every action needs your approval in TailShare. You choose the file locally.

TailShare uses an existing Tailscale connection or a direct connection over your LAN. On Android, sharing is built into [TailSocks](https://github.com/bropines/tailsocks) and works in SOCKS-only mode with no TUN interface.

<table>
<tr><td width="33%"><a href="docs/screens/windows-send-en.png"><img alt="Send files on Windows" src="docs/screens/windows-send-en.png"></a></td><td width="33%"><a href="docs/screens/linux-send-en.png"><img alt="Choose a recipient in GNOME" src="docs/screens/linux-send-en.png"></a></td><td width="33%"><a href="docs/screens/macos-send.png"><img alt="Choose a recipient on macOS" src="docs/screens/macos-send.png"></a></td></tr>
<tr><th>Windows</th><th>GNOME</th><th>macOS</th></tr>
</table>

The previews use sample data. Desktop clients and the browser interface support English and Russian from v0.3.1.

## Choose a client

| Platform | Getting started |
| --- | --- |
| Windows 10 and 11 x64 | Run the installer or extract the [portable ZIP](https://github.com/bropines/tailshare/releases/latest/download/TailShare-Portable-x64.zip) and open `tailshare.exe`. Keep both EXEs and `TailShare.portable` together. |
| Linux x86‑64 | Install the [GNOME client](linux/README.md) with GTK 4 and libadwaita. |
| macOS 13+ | Choose arm64 for Apple Silicon or x86_64 for Intel. |
| Android | In a TailSocks build with TailShare, open **Settings → Sharing → TailShare**. |
| Browser | Run `tailshare web` and open the private URL on the same computer to exchange text and links. |
| Terminal | Run `tailshare --help` for commands, JSON output and stdin/stdout support. |

[Installation, updates and signing information](docs/install.md)

## First transfer

1. Start Tailscale on both devices, or start SOCKS in TailSocks on Android. Enable TailShare. For a direct local transfer, choose LAN and verify the network on both devices.
2. Open **Pairing**. Verify the other device's QR code or compare its ID and SHA‑256 fingerprint. Repeat on the second device. In the interactive console use `peers` and `pin`.
3. Select a recipient and send a link such as `https://example.org/`. Check the sender on the other device and accept the request. Opening a received link is a separate action.

For two-way transfers, allow TCP 28116 between the two devices in your tailnet policy and local firewall. Keep the port off the public internet. Keep `identity.pem` private.

To share from the file manager, use **Send to → TailShare** in Explorer after `tailshare.exe shell install`, **Open With** or the Nautilus script in GNOME Files, or **Services** in Finder. In Windows, **Choose a recipient…** opens a review dialog. Clicking a paired device in the TailShare submenu immediately sends the selection, including hidden files inside folders. The receiver still approves the transfer.

## Large transfers

- The default inbox quota is **8 GiB**. Raise it on the receiver before a larger transfer. Exporting a copy needs additional space.
- A file or batch can be up to **1 TiB**. A directory tree can contain up to 4,096 entries, including empty directories. One approval covers the batch.
- File transfers use **4 MiB** blocks, SHA‑256 verification and 1–32 adaptive parallel requests. Short interruptions trigger retries of missing blocks. Small files and links can pass a large transfer in progress.
- Captions and links added to a file batch arrive as separate text files. TailShare uses its own mutually authenticated TLS protocol. The [LocalSend experiment](experiments/localsend/README.md) runs separately.

## Command line

After pairing, use the device ID from `peers`. Each send writes a JSON receipt to stdout. Progress goes to stderr.

```sh
tailshare peers
PEER='PHONE_ID'
tailshare probe --peer "$PEER" --timeout 15s
tailshare send --peer "$PEER" --progress file README.md
printf 'Hello from the laptop!\n' | tailshare send --peer "$PEER" text -
```

[CLI reference](desktop/CLI.md) · [Python and PowerShell examples](examples/README.md)

## Go SDK

Try a text transfer between two local endpoints with Go 1.27.5 or later. No account or other device is required.

```sh
git clone https://github.com/bropines/tailshare.git
cd tailshare
go run ./examples/loopback
```

Type `y` to accept or press Enter to decline. The [example](examples/loopback/main.go) shows how to create endpoints, pin keys and handle consent.

To embed the standard-library-only SDK in your Go module, run `go get github.com/bropines/tailshare@v0.3.7`. The host supplies transport, peer identification, trust policy and consent UI.

### Build the desktop client

Use Go 1.27.5 for the [desktop module](desktop/go.mod). For Windows, install Rust as well.

**Windows PowerShell**

```powershell
cargo build --locked --release --manifest-path rust-ui/Cargo.toml --target-dir dist/cargo
Copy-Item dist/cargo/release/tailshare-ui.exe dist
go -C desktop build -trimpath -o ../dist/tailshare.exe .
.\dist\tailshare.exe
```

**Linux and macOS console**

```sh
go -C desktop build -trimpath -o ../dist/tailshare .
./dist/tailshare listen
```

[SDK](SDK.md) · [Architecture](docs/architecture.md) · [Protocol](docs/protocol.md) · [Android integration](docs/integration.md) · [Build and test](CONTRIBUTING.md) · [More documentation in Russian](docs/README.md)

## Licensing and project policies

[SDK, daemon, IPC, Multipath, C ABI, Extensions API, Agent, MCP · BSD-3-Clause](LICENSES/BSD-3-Clause.txt) · [Applications · AGPL-3.0-only](LICENSES/AGPL-3.0-only.txt)

The [component grant](LICENSE) explicitly covers the Go SDK in v0.3.0, v0.3.1 and v0.3.2. See [embedding and distribution](LICENSING.md), [attribution](NOTICE) and [third-party notices](THIRD_PARTY.md).

[Privacy](PRIVACY.md) · [Security reports](SECURITY.md) · [Support](SUPPORT.md) · [Contributing](CONTRIBUTING.md) · [Conduct](CODE_OF_CONDUCT.md) · [Changelog](CHANGELOG.md)
