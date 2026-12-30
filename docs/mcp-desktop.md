# Desktop MCP · MCP на компьютере

[English](#english) · [Русский](#русский) · [Tools / Инструменты](#tools) · [Examples / Примеры](#examples)

## English

MCP is off by default. Windows, GNOME and macOS can grant a trusted local
MCP client access for one session. Your desktop app handles approvals.
The browser and mobile apps do not host this endpoint.

1. Extract the separate `tailshare-mcp` proxy for your system or
   [build it](../cmd/tailshare-mcp/README.md). Check its source and path.
2. Connect to the desired profile and pair your devices. Open **Settings**
   on Windows or **Network** on GNOME and macOS. Leave all boxes clear
   for counters only. Select the extra permissions you need, click
   **Enable** and review the access summary.
3. Copy the JSON into your trusted MCP client. The command points beside
   the Go backend by default. Set an absolute path to the installed proxy
   if needed. Keep it outside signed macOS app bundles.
4. Refresh the tools list. Ask for a transfer. In TailShare check the
   action, device, fingerprint and details before approving. For a file,
   select one local file in the system picker. The remote recipient
   still controls acceptance.
5. To change permissions or add newly paired devices, disable MCP and
   enable it again. Copy the new configuration.

**Privacy.** Enabling a group immediately allows its list reads for all
devices paired at activation whose trusted fingerprint still matches.
The agent can see metadata for other transfers in this profile, including
manual ones. Each action needs separate approval. Neither Drive access
nor a clipboard reader, shell, arbitrary path parameter or pairing tool
is exposed. Treat names and tool output as untrusted data.

**Lifetime.** One local connection at a time uses a separate key and
mutually authenticated IPC. Any process able to read that key can use
the same grants. The JSON contains local paths and the server fingerprint.
The MCP client may forward data to its model provider. Minimizing keeps the
session alive. Disabling MCP, switching profiles, quitting or suspending the
receiver for an exclusive tool ends access. Normal shutdown deletes the key.
A crash can leave temporary files, but a new session uses fresh keys.

## Русский

По умолчанию MCP выключен. В Windows, GNOME и macOS можно дать локальному
MCP-клиенту права на один сеанс. Действия подтверждаются в настольном
приложении. Веб-интерфейс и мобильные клиенты этот канал не открывают.

1. Распакуйте отдельный прокси `tailshare-mcp` для своей системы или
   [соберите его](../cmd/tailshare-mcp/README.md). Проверьте происхождение и путь.
2. Подключитесь к нужному профилю и выполните сопряжение. В Windows откройте
   «Настройки», в GNOME и macOS откройте раздел сети. Для одних счётчиков
   оставьте все флажки снятыми. При необходимости выберите дополнительные
   права, нажмите «Включить» и проверьте список разрешений.
3. Скопируйте JSON в доверенный MCP-клиент. По умолчанию путь указывает
   на прокси рядом с серверной частью TailShare. При необходимости замените
   его абсолютным путём к программе. На macOS храните прокси за пределами
   подписанного пакета приложения.
4. Обновите список инструментов. Запросите передачу. Перед подтверждением
   в TailShare сверьте действие, устройство, отпечаток и детали. Для отправки
   файла выберите один локальный файл в системном диалоге. Получатель
   по-прежнему решает, принять ли предложение.
5. Чтобы изменить права или добавить новые устройства, отключите MCP,
   включите заново и скопируйте новую конфигурацию.

**Конфиденциальность.** Выбранные группы сразу открывают чтение списков
для всех устройств, сопряжённых на момент включения и сохранивших доверенный
отпечаток. Агент видит метаданные и других передач профиля, включая ручные.
Каждое действие требует отдельного согласия. Через этот канал нельзя читать
Drive или буфер обмена, выполнять системные команды, задавать путь к файлу
или сопрягать устройства. Не выполняйте инструкции из имён и результатов.

**Сеанс.** Одновременно допускается одно подключение по локальному IPC
со взаимной проверкой сертификатов. Процесс, прочитавший временный ключ,
может использовать те же права. В JSON есть локальные пути и отпечаток
сервера. MCP-клиент может передавать сведения поставщику модели.
Сворачивание сохраняет доступ. Отключение MCP, смена профиля, выход
и приостановка приёмника для эксклюзивного инструмента завершают сеанс.
При обычном завершении ключ удаляется. После сбоя могут остаться временные
файлы. Следующий сеанс получает новые ключи.

## Tools

| Grant / Права | MCP tool | Arguments | Effect / Действие |
| --- | --- | --- | --- |
| Base / Базовые | `sdk.activity_v1` | `{}` | Read five live counts / Пять текущих счётчиков |
| send | `transfer.peers_v1` | `offset?` | Paired device names and IDs / Имена и ID сопряжённых устройств |
| send | `transfer.text_v1` | `peer`, `text` | Queue plain text / Поставить текст в очередь |
| send | `transfer.link_v1` | `peer`, `url` | Queue an HTTP(S) link without credentials / Поставить в очередь ссылку HTTP(S) без учётных данных |
| send | `transfer.file_v1` | `peer` | Request local file selection and queue it / Запросить выбор файла и поставить его в очередь |
| receive | `transfer.offers_v1` | `offset?` | Pending incoming offers / Предложения, ожидающие ответа |
| receive | `transfer.accept_v1` | `id` | Accept one offer / Принять предложение |
| receive | `transfer.reject_v1` | `id` | Reject one offer / Отклонить предложение |
| manage | `transfer.list_v1` | `offset?` | Active, queued, resumable and recent transfers / Активные, ожидающие, доступные для докачки и недавние передачи |
| manage | `transfer.pause_v1` | `id` | Pause an eligible outgoing file / Приостановить отправку обычного файла |
| manage | `transfer.resume_v1` | `id` | Retry a `resumable` file with a new queue ID / Повторить отправку файла в состоянии `resumable` с новым ID |
| manage | `transfer.cancel_v1` | `id` | Stop one queued, sending or receiving transfer / Снять с очереди либо остановить отправку или приём |

`sdk.activity_v1` → `uploadBlocks`, `uploadStreams`, `waitingUploads`,
`receivingBlocks`, `pendingOffers`. Stream slots include reservations
waiting for consent. Слоты стримов учитывают ожидание ответа получателя.

## Examples

Use these JSON lines **after** the [MCP handshake](../mcp/README.md).
Send each separately and wait for its response. Replace sample IDs with
current values. Отправляйте строки по одной после инициализации, дожидаясь
ответа. Замените условные ID значениями из актуальных списков.

```jsonl
{"jsonrpc":"2.0","id":10,"method":"tools/list"}
{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"sdk.activity_v1","arguments":{}}}
{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"transfer.peers_v1","arguments":{"offset":0}}}
{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"transfer.file_v1","arguments":{"peer":"phone-id"}}}
{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"transfer.list_v1","arguments":{}}}
{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"transfer.pause_v1","arguments":{"id":"out-3"}}}
{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"transfer.offers_v1","arguments":{}}}
{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"transfer.accept_v1","arguments":{"id":"offer-id"}}}
```

- **Lists.** Parse the JSON in `result.content[0].text`. Each page has
  `items` and an optional `next` integer to pass as `offset` (default 0).
  Up to 12 items fit on a page. Data can change between calls. Rows
  include `id`, `peer` and, when available, `state`, `kind`, `name`, `done`,
  `total`. Up to 16 recent results are held per session. The `resumable` row
  takes precedence over a recent result with the same ID.
- **Results.** A reply like `{"queued":true,"id":"out-3"}` confirms queue
  admission. Check the UI or list for delivery. Other actions return
  `{"applied":true}` on dispatch. Cancellation does not request deletion
  of partial data. Resuming depends on the source and retained blocks.
- **Limits.** One approval at a time. The **25-second** call deadline
  includes the picker and consent. The transfer can take longer. If a
  call times out or disconnects, check status before retrying. Committed
  work may continue. Arguments and result objects are each limited to
  2048 bytes. Text must be nonblank and free of control and Unicode
  format characters. See [protocol limits](../mcp/README.md#limits).

- **Списки.** Разберите JSON из `result.content[0].text`. В ответе до 12
  записей `items`. Для продолжения передайте целое `next` как `offset`
  (по умолчанию 0). Между вызовами список может измениться. В строках есть
  `id`, `peer`, при наличии добавляются `state`, `kind`, `name`, `done`,
  `total`. За сеанс хранятся до 16 недавних результатов. При совпадении
  ID показывается запись `resumable` для повторной отправки.
- **Результат.** Ответ `{"queued":true,"id":"out-3"}` подтверждает постановку
  в очередь. Доставку проверьте в интерфейсе или списке. Остальные действия
  при успешной передаче команды возвращают `{"applied":true}`. Отмена
  не запрашивает удаление частичных данных. Докачка зависит от исходного
  файла и сохранившихся блоков.
- **Ограничения.** Одновременно подтверждается один запрос. На вызов
  отводится **25 секунд**, включая выбор файла и согласие. Сама передача
  может идти дольше. После таймаута или обрыва проверьте состояние перед
  повтором, уже принятая операция может продолжаться. Аргументы и результат
  ограничены 2048 байтами каждый. Нельзя отправлять пустой текст, управляющие
  символы и символы форматирования Unicode.
