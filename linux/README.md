# TailShare for GNOME

[Русский](README.ru.md)

The Python app uses GTK 4 and libadwaita. It starts the adjacent `tailshare ui` executable and exchanges line-delimited JSON over standard input and output. The interface requires no web server or additional listening ports.

## Run

Use Linux x86-64, Python 3, PyGObject, GTK 4.10+ and libadwaita 1.5+. On Debian 13, install `python3-gi gir1.2-adw-1 gir1.2-gtk-4.0 adwaita-icon-theme librsvg2-common`.

From the directory containing the package, run the following commands.

```sh
sha256sum -c SHA256SUMS.gnome
tar xzf tailshare-linux-amd64-gnome.tar.gz
cd tailshare-linux-amd64-gnome
./tailshare.py
```

Keep `tailshare`, `tailshare.py`, `tailshare_i18n.py`, `file_manager.py` and both SVG files together. No installation or administrator privileges are required to run the app.

TailShare follows the GNOME color scheme. On supported versions of libadwaita, the system accent highlights actions, the selected network and progress indicators. The button on the right of the header shows connection status and opens **Network**. If the recipient is untrusted, **Transfer** offers to pair the devices.

## Tools and transfer settings

Open **Network → Tools** to choose a tool. Select a paired device explicitly, even when it is offline. Review the paths and device fingerprint before confirming. Some tools pause receiving while they run. Finish transfers, answer pending requests and stop Drive shares and mounts first. **Stop** requests cancellation. You can select and copy the last 65,536 characters of output. The window clears the output when you change tools, close it or switch profiles.

For a one-time guest download, show the QR code only to the intended recipient. Compare the full SHA-256 certificate fingerprint in the receiving browser before accepting. Never install the certificate. The QR code and URL disappear when you stop sharing or the session ends.

Under **Network → Profile limits**, QUIC is available with Tailscale, including automatic LAN selection. Calculating SHA-256 before sending adds a full read of the file. Both switches default to off.

## Language

Open **Network → Language** (**Сеть → Язык** in Russian). The default **System** option uses Russian for a Russian locale and English otherwise. Select **English** or **Русский** to override it.

The choice is saved in `$XDG_CONFIG_HOME/io.github.bropines.TailShare/language` under `~/.config` by default. It takes effect the next time the app opens. Finish active transfers before closing the window. The choice survives upgrades and also applies to `file_manager.py`. System dialogs and operating system diagnostics may use the desktop language.

## Send from GNOME Files

This integration is optional. Extract TailShare to a permanent directory and run the following command there as your own user.

```sh
/usr/bin/python3 file_manager.py install
```

- Select local files and folders in Nautilus. Use **Scripts → TailShare** in the context menu or **Open With → TailShare** for registered file types. You may need to reopen Files after installation.
- TailShare opens a window or shows the selection in the running instance. Choose a trusted recipient for each new selection. Refreshing devices does not select a recipient. Click **Review…** in **From Files**, check the recipient and full paths, then click **Send**. Folders include their contents. Message drafts stay local.
- The × button clears the selection and leaves the original files untouched. A second launch cannot replace an existing selection. If the recipient or file changes, review the selection again.
- Choose up to 4,096 items in a local directory. URIs, symlinks, special files and paths with control characters are unsupported. For selections that exceed the system command-line length limit, use the app's file picker.

To upgrade in place, run the installation command again. The launcher and icon checksums live in `$XDG_DATA_HOME/tailshare/launchers-v1.json`. Before moving the application, remove integration from its old directory.

```sh
/usr/bin/python3 file_manager.py uninstall
```

The installer manages `applications/io.github.bropines.TailShare.desktop`, `nautilus/scripts/TailShare` and two icons in `icons/hicolor` under `$XDG_DATA_HOME` (normally `~/.local/share`). It leaves startup settings, default applications and unrelated or modified files alone. If a conflict occurs, inspect the reported path.

## First transfer

1. TailShare connects to the installed Tailscale service at launch. For direct transfers on a trusted LAN, open **Network** and select the private IPv4 address on each device. Switching networks interrupts active transfers.
2. In **Trust**, show your QR code to the other device. Open their QR image or paste the pairing code in the fingerprint field. To pair manually, enter the device ID and full fingerprint. Compare both fingerprints before confirming. LAN IDs look like `lan:192.168.1.12`.
3. Refresh devices with the header button or Ctrl+R. In **Transfer**, choose the recipient and content. Files and folders require local paths. Clipboard use is manual. Pasting text updates the draft. **Clipboard image** displays a preview before sending a PNG. Clipboard limits are 64 MiB, 32 × 1024² pixels and 32,768 pixels per side.
4. In **Inbox**, accept or decline the request. A batch or folder requires one approval. To export it, choose a new file or directory name. Session history keeps the last 16 received items.
5. Closing the window stops the service and incoming transfers. Select LAN again on the next launch if needed.

## Messages with attachments

1. Choose a recipient and type your message. Check **Link** to send an address.
2. Use the paperclip next to **Send** and choose **With files…** or **With a folder…**. The regular **Files** section leaves the message draft on the computer.
3. Review the recipient, attachments and full message. Select **Send together**. Cancelling leaves the draft available for reuse.
4. Accept the bundle on the other device. When you export it to a new folder, the UTF-8 message appears at the root as `001-text.txt` or `001-link.txt`. Rename any attachment with a conflicting name before sending.

GNOME supports text up to 64 KiB or links up to 16 KiB, and up to 4,096 items including the message and nested folders. The command to the Go service, including paths and message, must fit in 512 KiB. The recipient needs P4 batch support.

File type hints use extensions such as `.vcf` for contacts, `.ics` for calendars, `.gpx` for locations, `.md` for notes, `.flac` for audio and `.mp4` for video. These hints do not verify contents. Opening links and importing attachments are manual.

## Progress

Outgoing transfers appear below the recipient. Incoming transfers appear in **Inbox**. The × button on a row cancels that transfer only.

| Stage | Meaning |
| --- | --- |
| Preparing or waiting for approval | TailShare is checking source files or waiting for the recipient. Speed estimates appear once bytes begin moving. |
| Progress bar and percentage | The row shows bytes, speed and estimated remaining time. Long transfers include hours, minutes and seconds. |
| Waiting for data | The byte count has been unchanged for 15 seconds. Speed and time estimates return when the transfer resumes. |
| Verifying and saving | The recipient has all bytes and is checking the contents before saving. |
| Waiting for delivery confirmation | The sender has sent all blocks. Keep both apps open until **Delivered** appears. |

## Links and limits

- **Open…** shows the full address and a choice of registered handlers for HTTP(S), tg, discord, spotify, zoommtg and steam links with a host after //. Remember a choice for one scheme within TailShare, or select **System default**. Every launch requires confirmation.
- Sending a batch or folder requires a receiver with P4 or later. Files and empty directories travel without ZIP compression. One request supports 4,096 entries, up to 32 path components and 1 TiB. JSON containing local paths must fit in 500 KiB.
- In **Network**, set the inbox limit from 1 MiB to 8 TiB (default 8 GiB) and combined upload rate in KiB/s. Use 0 for unlimited speed or at least 64 KiB/s. Check free space before large transfers. Applying limits reconnects the client and interrupts transfers.
- **Transfer** shows concurrent sends, speed and remaining time. Cancel a single transfer or all sends. Text, links and small files can finish before a large file. After a short interruption, TailShare retries missing blocks within the session. A new attempt after the session ends requires approval for single files and a full resend for bundles.

## Optional MCP access

In **Network → MCP access**, enable diagnostics for one session. Leave all three boxes unchecked for counts only. You can separately grant access to paired devices and sending, incoming offers, and transfer management. Each grant exposes its list immediately, including device IDs or file names. You must approve each action. Only the local file picker can supply a file to send.

Install the separate `tailshare-mcp` proxy, copy the JSON into a trusted local MCP client and check the program path. Disable MCP to revoke access. If a dialog is already open, close it and ask the client to retry. See [desktop MCP](https://github.com/bropines/tailshare/blob/main/docs/mcp-desktop.md).

## Development

From the source directory `linux`, run `sh ../desktop/build.sh`, then `./build.sh`. Packaging checks the Go binary checksum and writes the archive and `SHA256SUMS.gnome` in `dist`.

Use a clean test profile without a saved language override or a connection to a user's Tailscale service.

```sh
for language in en ru; do
    LANGUAGE="$language" dbus-run-session -- xvfb-run -a /usr/bin/python3 -B -m unittest -v
    LANGUAGE="$language" ./test-isolated.sh dbus-run-session -- xvfb-run -a
done
```

The integration test uses `unshare -Urn`, a dummy interface, two GTK windows and two Go processes. It needs iproute2, util-linux, user network namespaces and a built Linux binary in `dist`. It covers mutual QR pairing, limits, text, reverse folder transfer, exports, a priority link during a batch, image preview, independent cancellation and rejection. A second launch on a private D-Bus tests reviewing files and folders in an existing window. Tests for text with a vCard and a link with a folder verify one approval and identical exported bytes.

Run `TAILSHARE_TEST_LARGE=1 ./test-isolated.sh dbus-run-session -- xvfb-run -a` with 6 GiB free for an optional large-transfer test. It sends 2 GiB plus 12,345 bytes, disables loopback for 31 seconds **inside the isolated namespace only**, checks the stalled state on both sides, resumes without a second approval and compares SHA-256 after export.

The layout follows GNOME guidance for [header bars](https://developer.gnome.org/hig/patterns/containers/header-bars.html), [buttons](https://developer.gnome.org/hig/patterns/controls/buttons.html), [styling](https://developer.gnome.org/hig/guidelines/ui-styling.html), [icons](https://developer.gnome.org/hig/guidelines/app-icons.html) and [view switchers](https://developer.gnome.org/hig/patterns/nav/view-switchers.html).
