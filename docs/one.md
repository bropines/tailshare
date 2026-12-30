# TailShare 1.0 development branch

These changes are under test. The latest published installer does not include them. Build from the repository root with `go -C desktop build -o ../dist/tailshare .`. To omit quic-go use `go -C desktop build -tags noquic -o ../dist/tailshare .`. The standalone root SDK stays dependency-free.

| Optional feature | How it starts | Scope |
| --- | --- | --- |
| [Compression](codec.md) | Both endpoints select compression or pass `--compress` | Negotiated chunk PUTs. A sender rate cap or eco mode skips compression. |
| Eco mode | Transfer settings or `--eco` | Two streams per class at most. A lower cap still applies. No optional compression. |
| [QUIC](../transport/quic/README.md) | `--quic` on send, receive or probe | Tailscale one-shot CLI. UDP with separate mTLS. Only handshake timeout permits TCP fallback. |
| [Drive](drive.md) | Enable Drive or run `drive share` | Read-only folders, local player bridge, [cache and offline pins](cache.md), optional [Cloud Files](cloud.md), FUSE and Apple providers |
| [Deferred relay](../relay/README.md) | Separate Linux executable | Explicit encrypted deposit and pickup over HTTPS |
| [Outbox and groups](outbox.md) | `outbox add` followed by `outbox run` | A pass processes due jobs. Use a scheduler for unattended use. |
| [Consent rules](rules.md) | `rules create`, then `rules run` | One file or image per invocation within peer, quota, count and expiry limits |
| [Incremental folders](sync.md) | `sync push` and optional `sync inbox` | Two-way exchange, conflict copies, history and optional trash with `sync exchange`. |
| [Clipboard](clipring.md) | `clip send`, `paste`, `open` or `history` | Manual only. History is session-local. Remote open needs confirmation. |
| [Guest QR](guest.md) | `guest` and confirmation | One HTTPS download over a selected LAN. Check the temporary certificate. |
| [Nearby](nearby.md) | `nearby` | Linux BLE discovery. Existing USB IP interfaces on Windows and Linux. |
| [Quick Drop](quickdrop.md) | Windows appearance settings | Drop panel with recipient review |
| [Browser extension](../browser/README.md) | Separate installation and explicit click | Chrome, Edge and Firefox |

CLI progress uses stderr. The optional JSON fields payload, reused, retries and window count acknowledged chunk body bytes, bytes confirmed from Partial v2, network retries and the current sender window. These are diagnostics, excluding TLS, headers and failed payloads. Counters do not measure throughput at the NIC.

## Что включается автоматически

Новые службы и расширения по умолчанию выключены. Для обычной отправки сохранены проверка ключей, согласие, адаптивное число потоков, проверка SHA-256 и докачка. Когда обе стороны поддерживают Partial v2, они согласуют карту блоков автоматически. После обрыва часть файла остаётся в закрытой папке. Для явного удаления используйте «Отменить и удалить» или команду `partials --discard KEY`. Для новой отправки после завершения сессии снова выберите файл и подтвердите приём.

Настройки энергосбережения и сжатия относятся к профилю. Сжатие работает только при явном включении на обеих сторонах. Сохранение лимитов переподключает клиент. Остальные команды из таблицы запускаются отдельно. Доступ через браузер, BLE, гостевой QR и Drive требует отдельного действия. Большинство новых инструментов доступны пока только в CLI. Версию 1.0 ещё не выпускали.
