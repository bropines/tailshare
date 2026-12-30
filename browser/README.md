# TailShare browser extension

The toolbar popup shows the current HTTP(S) URL or selected text in the main frame. Review the entire value, including any query tokens and fragment. Enter the exact **id** from a pinned entry in `tailshare peers`, then click **Confirm and send**. Keep the popup open for the result. Closing it can interrupt delivery or hide the acknowledgement. Check the recipient before retrying.

Only that click invokes the local desktop host. It sends a single link (16 KiB) or UTF-8 selection (64 KiB) through the current Tailscale profile with the desktop client's existing pin checks and recipient policy. Pair both devices in TailShare first. The extension stores no content or peer IDs and has no background listener, clipboard access or automatic link opening. Selected text is unavailable on restricted pages, in subframes or when the selection exceeds the limit.

## Local installation

Use a desktop binary from this revision with `browser-host` support. Keep the binary and extension in trusted locations. Python 3.8+ is only required for registration. Run these commands from the repository root as the browser user. Substitute the absolute executable path and actual extension ID. On Windows use `py -3` and the path to `tailshare.exe`.

* Chrome and Edge — enable developer mode in `chrome://extensions` or `edge://extensions`, choose **Load unpacked**, select `browser/extension`, then copy its ID. Run the matching command below.
* Firefox — open `about:debugging#/runtime/this-firefox`, choose **Load Temporary Add-on**, and select `browser/extension/manifest.json`. Reload it after restarting Firefox. The extension ID is fixed.

```sh
python3 browser/host.py chrome --install /absolute/path/to/tailshare --id EXTENSION_ID
python3 browser/host.py edge --install /absolute/path/to/tailshare --id EXTENSION_ID
python3 browser/host.py firefox --install /absolute/path/to/tailshare
```

Registration replaces the per-user TailShare host manifest for the selected browser and, on Windows, its HKCU registration. Repeat after changing paths or extension IDs. The installer targets regular Windows, macOS and Linux installations. Sandboxed browser packages may need separate integration. To uninstall, remove the extension in the browser and run `python3 browser/host.py chrome --remove` (substitute `edge` or `firefox` as appropriate).

The desktop executable accepts the browser's native arguments directly. No shell wrapper, web server or separate daemon is needed. See the [Chromium host protocol](https://developer.chrome.com/docs/extensions/develop/concepts/native-messaging) and [Firefox host protocol](https://developer.mozilla.org/en-US/docs/Mozilla/Add-ons/WebExtensions/Native_messaging).

## Local checks

```sh
(cd desktop && go test -run '^TestBrowser' .)
python3 browser/test_host.py
```
