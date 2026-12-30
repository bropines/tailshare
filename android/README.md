# TailShare for Android · standalone preview

This optional client runs independently of TailSocks. It uses Kotlin, Jetpack
Compose Material 3 and the Go SDK in this checkout. Android 8 (API 26) or newer
is required, with an arm64-v8a or x86_64 process. Application ID
`io.github.bropines.tailshare` has its own private keys, pairings and inbox.
The UI follows the system language (English or Russian) and theme.

## Connect

1. Open **Setup**, select one trusted interface and tap **Start**. The app binds
   TCP 28116 only on the chosen address. Stop the other receiver first if it
   owns that endpoint. Changing networks stops the session. Reconnect manually.
2. On a private IPv4 LAN, use the same subnet. Optional **Advertise in LAN**
   answers local discovery requests with the public fingerprint. **Search LAN**
   is user initiated. Network isolation or broadcast filtering may prevent
   discovery. Manual code exchange still works if TCP is reachable.
3. For Tailscale, run a separate Android VPN client with a reachable
   100.64.0.0/10 address and use this Android device's stable node ID from
   `tailshare peers` on a desktop. Supply the remote IPv4 address alongside
   the desktop pairing code. Android reports a VPN transport and address,
   but this app has no Tailscale LocalAPI or WhoIs access. It associates
   each source IP with a manually verified unique ID and verifies its pinned
   key over mTLS. Verify the node ID, IP and fingerprint on a trusted channel.
   An external SOCKS-only server does not supply a VPN interface.
4. In **Devices**, exchange pairing codes or read a QR code from a selected
   image (up to 8 MiB and 8192 × 8192). Verify fingerprints on **both**
   devices before pairing. Forget and re-pair changed keys or addresses.
   Discovery alone grants no access. LAN and VPN pin lists are separate.
5. Keep the receiver open. The app has no foreground service or notifications.
   A session can remain active while the activity is in the background,
   subject to Android process management. Open **Setup → Stop** to disconnect.

## Transfer and storage

- Choose a paired recipient, enter text or a link and/or choose up to 32 files.
  You can also use Android Share. Sharing creates a draft requiring explicit
  sending. Clipboard access is manual. Opening a link requires confirmation.
- Files use duplicated, seekable regular file descriptors from the Storage
  Access Framework. Ordinary files need no additional copy. A provider
  delivering a pipe or socket requires a temporary, unlinked copy, limited
  to the smallest of 256 MiB, the configured quota and free space minus
  32 MiB. The copy is dropped on close or process death. A provider that
  stops delivering data for 30 seconds can time out. For larger streamed
  documents, save a local file first.
  Files in a selection are offered separately and sent sequentially. The SDK
  manages parallel chunks within each transfer. Directory sending is absent.
- Confirm incoming offers in **Inbox**. Use **Save as** for each received
  file, including members of received batches. Export creates another copy.
  **Delete** removes the private copy only. Text and links are session UI
  history held in memory. An interrupted resumable file can be offered again
  with consent. **Cancel and discard** removes a received partial.
  **Clear partials** removes inactive SDK partials.
- **Drive** lists a paired device's published files on request. **Download**
  verifies a snapshot into the same quota-managed inbox as incoming transfers.
  Drive downloads do not resume. This client has no local Drive publisher,
  mounted filesystem, Android DocumentsProvider or persistent smart cache.
- Stop to edit the inbox quota (default 8192 MiB), bandwidth (0 or at least
  64 KiB/s), stream ceiling (0 automatic, 1–32), power saving, compression,
  pre-hashing or optional JSON ACL. Invalid policies block startup. An empty
  policy adds no restrictions beyond the SDK and pairing checks. For example,
  replace the ID below with a paired peer to limit exchange to text and files.

```json
{"version":1,"default":"deny","devices":{"lan:192.168.1.20":{"send":["text","file"],"receive":["text","file"]}}}
```

## Build and test

Use JDK 21, Gradle 9.2.1, Go 1.27.5, Android SDK Platform 36, Build Tools
35.0.0 and NDK 28.2.13676358. The first build downloads dependencies. Set
`ANDROID_HOME` (defaults to `$HOME/android-sdk`) and optionally `GRADLE` to
the Gradle executable path. Run in this directory.

```sh
./build.sh :app:assembleDebug :app:testDebugUnitTest :app:lintDebug
./test-lan.sh
```

The build produces `app/build/outputs/apk/debug/app-debug.apk` signed with
a local debug key. It is for testing only. The build script regenerates the
AAR, runs Go tests with the race detector and prepares license assets.
The Linux integration test requires iproute2 and unprivileged user/network
namespaces. It creates a private dummy network for the bridge tests. This
does not exercise Android UI, device VPN routing, SAF providers or the
behavior of real Wi-Fi interfaces.

This client is AGPL-3.0-only. The SDK is BSD-3-Clause. See the repository
LICENSE and the license texts under **Setup → Licenses**.

## Sending and sharing

Choose **Send**, **Inbox** or **Devices** at the top. The drive and settings
icons open Drive and network settings. The main button stays below the draft.
Connect to a trusted network, pair the other device, then select a recipient.

- **Files** opens Android's multi-document picker. **Gallery** opens the
  system photo and video picker. **Audio** filters for audio. **More**
  offers common document, archive, image, video, contact and calendar filters.
  Each selection adds to your draft. Remove one attachment with its cross.
- Share from another app with Android Share, including multiple attachments
  and accompanying text. If your draft already has content, add to it,
  replace it or keep it unchanged. The system text-selection action also
  works in apps that support PROCESS_TEXT. Review the recipient and confirm.
- In **Inbox** the share icon opens the Android chooser for one received item.
  The chosen app gets read access to that specific file and can keep a copy.
  Never send a sensitive file to an app you do not trust.

## Обмен на Android

На вкладке «Обмен» можно собрать сообщение и до 32 вложений за несколько
выборов. «Файлы» открывают системный выбор документов. В «Галерее» доступны
фото и видео. В меню «Ещё» есть фильтры для документов, архивов, контактов
и календарей. Крестик убирает вложение из черновика и сохраняет оригинал.

Для отправки из другой программы выберите «Поделиться → TailShare».
Существующий черновик можно дополнить, заменить или оставить. Формат
ссылки автоматически распознаётся для одного адреса HTTP или HTTPS.
Проверьте получателя и подтвердите отправку. В «Приёме» значок «Поделиться»
передаёт выбранному приложению текст или доступ на чтение одного файла.
Приложение может сохранить копию. Сеть и лимиты доступны по шестерёнке.
