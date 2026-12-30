# MCP diagnostics · Диагностика MCP

## English

In the beta desktop apps, open Settings on Windows or Network on GNOME
and macOS. Connect to a profile and confirm **Enable** in MCP diagnostics.
Install the separate `tailshare-mcp` proxy for your platform. Copy the JSON
to your local MCP client. Check the absolute executable path before use.
The default points beside the Go backend. If the proxy is elsewhere, change
the path in the JSON. On macOS keep the proxy outside the signed app bundle.

The only desktop tool is `sdk.activity_v1`. Its five counters measure active
file upload slots, reserved stream slots, waiting uploads, active receiving
blocks and offers awaiting your decision. They can change between samples.
They exclude filenames, device IDs, paths and payloads. There is no send,
Drive, clipboard, settings or arbitrary execution permission. The [SDK
integration](../agent/README.md) has separately registered capabilities.

The JSON contains local paths and the server fingerprint. Only use it with
a trusted client. Any same-user process able to read the temporary key
can obtain these counters during this session. The MCP client controls
what it sends to an external model. Only one connection is allowed at a
time. Select **Disable** to disconnect it and delete the key. Quitting,
switching profiles or suspending the receiver for an exclusive tool stops
the endpoint. Minimizing to the tray leaves the session running.

## Русский

1. Установите отдельный прокси `tailshare-mcp` для своей системы.
2. Подключитесь к профилю. В Windows откройте «Настройки», в GNOME и macOS
   откройте раздел сети. Подтвердите включение диагностики MCP.
3. Скопируйте JSON в доверенный MCP-клиент. Проверьте абсолютный путь к
   исполняемому файлу. По умолчанию он указан рядом с серверной частью
   TailShare. Если прокси установлен отдельно, замените путь. На macOS
   держите прокси за пределами подписанного приложения.
4. Запросите список инструментов. Доступен только `sdk.activity_v1`.
5. Для отзыва доступа нажмите «Отключить». После повторного включения
   понадобится новая конфигурация.

| Счётчик | Значение |
| --- | --- |
| uploadBlocks | Занятые слоты отправки блоков |
| uploadStreams | Занятые слоты потоков, включая ожидание согласия |
| waitingUploads | Запросы, ожидающие свободного слота |
| receivingBlocks | Активные операции приёма блоков |
| pendingOffers | Предложения, ожидающие решения пользователя |

Настольный клиент не выдаёт через MCP сведения о файлах и устройствах.
Отправка, чтение Drive и работа с буфером через эту настройку недоступны.
Конфигурация содержит локальные пути и отпечаток сервера. Приложение,
которое сможет прочитать временный ключ, получит доступ к счётчикам на время
сеанса. Что именно увидит внешняя модель, зависит от настроек MCP-клиента.

Одновременно допускается одно подключение. Сворачивание в трей сохраняет
доступ. Выход, смена профиля и инструменты с остановкой приёмника завершают
сеанс. После аварийного выхода временные файлы могут остаться на диске,
но новый сеанс создаёт другую пару ключей. При обычном завершении ключ
удаляется. Если удалить его не удалось, интерфейс сообщает об ошибке.
