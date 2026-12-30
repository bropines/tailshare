# Privacy and local data · Данные и конфиденциальность

This describes the TailShare desktop clients. Embedding applications such as TailSocks control their own storage, permissions, logging and retention.

| Data | Location and control |
| --- | --- |
| Identity and pairings | The active profile contains `identity.pem` and `pins.json`. Protect them. Removing a peer's trust does not remove copies it already received. |
| Received files | The profile inbox holds accepted files. Partial transfers may leave resume state. Review the inbox and backups before deleting a profile. |
| Clipboard, text and links | Desktop sharing is user initiated. Terminals, clipboard managers, notifications, browsers and target applications can retain content. |
| [Desktop MCP](docs/mcp-desktop.md) | Off by default. Enabling grants access to counts for one session. Optional groups immediately expose paired names and IDs, incoming offer metadata or transfer metadata, including file names, sizes, progress and up to 16 recent results. This can include manually started transfers. Each action needs local approval. |
| Web interface | A loopback server uses a temporary access link. The browser may retain the language preference. Stop the interface to end access. See [web controls](docs/web.md). |
| Drive | A published tree includes hidden files and relative names. Web session holders can request text and image previews. Local cache blocks, pinned names, indexes and exported files are unencrypted. Clear pins from Drive or use the offline CLI. OS file providers can retain copies. |
| Sync and delivery | History, outgoing snapshots and the outbox may contain plaintext files, locations and hashes. The optional standalone relay stores encrypted contents and observes size and access times. |
| Network data | Transfers disclose the offered metadata to the recipient before acceptance. Peers and network services can observe connection information. Tailscale coordination and relays have their own policies. LAN uses the selected local network. |
| Auto routing | After approval, LAN discovery reveals the device name and the public fingerprint of this TailShare profile to the subnet. Windows saves the approved Network List Manager ID in the profile. Select Tailscale to clear it. Direct LAN traffic uses mutual TLS and runs outside Tailscale network policy. |
| Desktop integration | Installed Windows copies can store appearance and optional startup settings in the user's registry. When Explorer integration is enabled, Windows stores up to 14 paired device labels, short fingerprint prefixes and opaque selection tokens in per-user menu entries. Refresh the device list after changes or use `tailshare shell remove` to remove the entries. OS shortcuts, shell integration and recent-item lists may persist separately. |

The MCP configuration includes local paths and the server fingerprint. A process that can read the temporary key can use the same grants. Normal shutdown deletes the key. After a crash temporary files can remain and a new session uses fresh keys. The MCP client may share requests and responses with its model provider. Disabling access leaves already queued work and data previously shared with the client in place.

Installed profile roots are `%LOCALAPPDATA%\TailShare` on Windows, `~/Library/Application Support/TailShare` on macOS and `$XDG_CONFIG_HOME/TailShare` or `~/.config/TailShare` on Linux. Windows portable from v0.3.2 uses `Data` beside the executables. Each profile is scoped to the current identity. Check the active location before cleanup.

Stop transfers and exit the app before removing data. Save wanted files first. Uninstalling the client can leave the profile in place. Removing the private key requires new pairing. Revoke trust on other devices if an identity is lost. For distribution, never include the profile or its backups.

## По-русски

[Настольный MCP](docs/mcp-desktop.md) по умолчанию выключен. При включении доступны счётчики. Дополнительные права сразу открывают имена и ID сопряжённых устройств, сведения о предложениях или передачах, в том числе начатых вручную. Могут быть видны имена и размеры файлов, прогресс и до 16 недавних результатов. Каждое действие требует подтверждения. В конфигурации есть локальные пути и отпечаток сервера. Программа, прочитавшая временный ключ, получит те же права. При выходе ключ удаляется. После сбоя могут остаться временные файлы, для нового сеанса создаются новые ключи. MCP-клиент может передавать запросы и ответы поставщику модели. Отключение доступа сохраняет уже поставленные в очередь задания и ранее полученные клиентом данные.

В профиле хранятся ключ устройства, доверенные устройства и входящие файлы. У portable с v0.3.2 каталог `Data` расположен рядом с EXE. Не передавайте его другим. Перед удалением данных завершите работу и сохраните нужные файлы. После удаления ключа потребуется повторное сопряжение. Удаление приложения может сохранить профиль.

Перед приёмом получатель видит сведения о предложении. Буфер обмена, уведомления, браузер и терминал могут сохранять содержимое. Не публикуйте временную ссылку веб-интерфейса. Для завершения доступа остановите его. Параметры хранения в приложениях со встроенным SDK определяет разработчик приложения.


В режиме «Авто» устройства в выбранной подсети могут узнать имя компьютера и публичный отпечаток профиля TailShare. В Windows сохраняется идентификатор подтверждённой сети. Для удаления этого разрешения выберите Tailscale. Прямые соединения LAN используют mTLS и идут вне сетевых правил Tailscale.

## Optional features in development

[Feature controls](docs/one.md) are explicit. Outbox stores absolute paths and digests, group membership and pairing metadata in the profile, and stages one temporary file per attempt. Sync stores hashed path names, sizes and timestamps. Rules store identities, limits and expiry. Treat the whole profile as private. Guest QR authorizes one browser download. BLE advertising makes the service visible nearby. Drive snapshot IDs can reveal identical content. The local player URL grants access until expiry. Windows can retain hydrated data past session termination. No clipboard monitor is installed.

[Дополнительные функции](docs/one.md) включаются отдельно. В профиле сохраняются пути и хеши отложенных файлов, группы, правила приёма и сведения о синхронизации. Во время отправки из очереди создаётся временная копия. BLE-объявление видно окружающим. Гостевой QR разрешает одно скачивание. Берегите ссылку для плеера и идентификатор снимка. Загруженные Windows данные Drive могут остаться на диске после завершения сеанса.
