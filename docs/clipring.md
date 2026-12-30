# Manual clipboard sharing

Use the Tailscale peer IDs from `tailshare peers`. Verify and pin both devices first.
The receiver needs the TailShare listening port, so close other listeners on that device.
Start the receiver first. Each command receives at most one matching offer.

| Receiver | Sender |
| --- | --- |
| `tailshare clip paste SENDER` | `tailshare clip send RECEIVER text` |
| `tailshare clip paste SENDER link` | `tailshare clip send RECEIVER link` |
| `tailshare clip open SENDER` | `tailshare clip send RECEIVER link` |

`clip send PEER` reads once. It recognizes a single HTTP(S) URL as a link and
sends other content as text, preserving whitespace. Specify `text` to copy a URL
as plain text. The usual SDK text and link offers work from other clients too.
Limits are 64 KiB of UTF-8 text or 16 KiB for a link. Linux clipboard access
requires wl-clipboard, xclip or xsel.

Running the receiver authorizes delivery to memory from that pinned peer.
The sender's delivery receipt only means the data arrived. Review the quoted
content in your terminal, then enter the displayed code to approve the action.
Enter alone declines. Paste replaces the local clipboard. Press the normal paste
shortcut yourself in the destination app. Open passes an HTTP(S) URL to the
system browser. Always check the host before approving. Browser history,
terminal logs and OS clipboard managers may retain content.

## Local history

Run `tailshare clip history`. Use `capture` to read once and `list` to see kinds
and byte lengths. The newest entry is 1. Capturing a duplicate moves it to the
front. Up to ten distinct values remain in this process only. Use `show 1` to
reveal a value, `copy 1` to restore it, or `send 1 PEER` to share it.
`clear` drops all entries and `quit` ends the session. Neither wipes the system
clipboard or terminal scrollback. No polling, received items or disk history.
