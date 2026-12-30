# TailShare 1.0 development branch

These changes are under test. The latest published installer does not include them. Build from the repository root with `go -C desktop build -o ../dist/tailshare .`. To omit quic-go use `go -C desktop build -tags noquic -o ../dist/tailshare .`. The standalone root SDK stays dependency-free.

| Optional feature | How it starts | Scope |
| --- | --- | --- |
| [Compression](codec.md) | Both endpoints select compression or pass `--compress` | Negotiated chunk PUTs. A sender rate cap or eco mode skips compression. |
| Eco mode | Transfer settings or `--eco` | Two streams per class at most. A lower cap still applies. No optional compression. |
| [QUIC](../transport/quic/README.md) | `--quic` on send, receive or probe | Native Tailscale setting and CLI. UDP with separate mTLS. An outgoing handshake timeout allows TCP fallback. A busy UDP port leaves TCP listening. |
| [Drive](drive.md) | Enable Drive or run `drive share` | Read-only folders, local player bridge, [cache and offline pins](cache.md), optional [Cloud Files](cloud.md), FUSE and Apple providers |
| [Deferred relay](../relay/README.md) | [Desktop tools](relay.md) and separate Linux service | Explicit encrypted deposit and pickup over HTTPS |
| [Outbox and groups](outbox.md) | `outbox add` followed by `outbox run` | A pass processes due jobs. Use a scheduler for unattended use. |
| [Access policy](acl.md) | Access control in Tools or `acl check`, `acl apply` | Per-profile restrictions on sending, receiving and Drive. No implicit consent. |
| [Consent rules](rules.md) | `rules create`, then `rules run` | One file or image per invocation within peer, quota, count and expiry limits |
| [Incremental folders](sync.md) | `sync push` and optional `sync inbox` | Two-way exchange, conflict copies, history and optional trash with `sync exchange`. |
| [Clipboard](clipring.md) | `clip send`, `paste`, `open` or `history` | Manual only. History is session-local. Remote open needs confirmation. |
| [Guest QR](guest.md) | `guest` and confirmation | One HTTPS download over a selected LAN. Check the temporary certificate. |
| [Nearby](nearby.md) | `nearby` | Linux BLE discovery. Existing USB IP interfaces on Windows and Linux. |
| [Quick Drop](quickdrop.md) | Windows appearance settings | Drop panel with recipient review |
| [Browser extension](../browser/README.md) | Separate installation and explicit click | Chrome, Edge and Firefox |

CLI progress uses stderr. During a resume the speed estimate counts only newly transferred logical bytes. Bytes verified from disk still advance progress. The optional JSON fields payload, reused, retries and window count acknowledged chunk body bytes, bytes confirmed from Partial v2, network retries and the current sender window. These are diagnostics, excluding TLS, headers and failed payloads. Counters do not measure throughput at the NIC.

## Что включается автоматически

Новые службы и расширения по умолчанию выключены. Для обычной отправки сохранены проверка ключей, согласие, адаптивное число потоков, проверка SHA-256 и докачка. Когда обе стороны поддерживают Partial v2, они согласуют карту блоков автоматически. После обрыва часть файла остаётся в закрытой папке. Для явного удаления используйте «Отменить и удалить» или команду `partials --discard KEY`. Для новой отправки после завершения сессии снова выберите файл и подтвердите приём.

Настройки энергосбережения и сжатия относятся к профилю. Сжатие работает только при явном включении на обеих сторонах. Сохранение лимитов переподключает клиент. Остальные команды из таблицы запускаются отдельно. Доступ через браузер, BLE, гостевой QR и Drive требует отдельного действия. В Windows откройте «Настройки → Инструменты», в GNOME и macOS — «Сеть → Инструменты». Версию 1.0 ещё не выпускали.

## Native desktop tools

On Windows open Settings → Tools. On GNOME and macOS open Network → Tools. On macOS enable Show Tools to add the page. A connected backend supplies the operations available on the current system and route. Manual LAN offers guest access, supported nearby options and the relay client. Select Tailscale or Auto for the full set. Reconnecting clears the session clipboard.

- **Sync** — Preview changes first. For two-way exchange, use dedicated folders and the same share name. Choose Receive first on one device and wait for “listening” in its output before starting the other. The ordinary listener pauses during exchange, one-shot inbox and rule runs. Stop Drive and complete any pending transfers first. Resume the web interface manually afterwards.
- **Outbox and rules** — Adding jobs schedules them locally. Run the queue to process due items. Creating a rule saves its constraints. Run the rule to listen for a matching file. No unattended scheduler starts automatically.
- **Clipboard** — Capture entries manually. List shows numbered previews with byte counts. Read the full entry before sending. Capturing a new entry changes the numbering.
- **Nearby** — Check the selected subnet before creating a guest QR. Anyone on that subnet who sees the link can claim the download. Compare the complete fingerprint before accepting the certificate. Stop if the browser cannot show it. Never install the certificate.
- **Transport** — Test a paired device or send a stream to a compatible receiver. The optional prehash setting adds an initial read for ordinary file sends. SHA-256 verification remains mandatory either way.
- **Offline relay** — Follow the [key and digest procedure](relay.md). Share the digest independently of the relay.

The [browser interface](web.md) offers a limited diagnostic summary and an authenticated peer probe. Native tool results stay in the application.
