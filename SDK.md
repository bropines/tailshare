# Встраивание TailShare в Go

[RC.2 · Обёртки и общий API](docs/embedded-rc2.md) · [Встроенный Tailscale](transport/tsnet/README.md)

SDK после beta.1 · [Запись Drive](docs/drive-write.md) · [Каталог и кеш](docs/cache-profile.md) · [Планировщик](docs/sync-scheduler.md) · [LocalSend](docs/localsend.md) · [Проверки кандидата](docs/sdk-one-test-plan.ru.md)

SDK, daemon, IPC, Multipath, C ABI, Extensions API, Agent, MCP · [BSD-3-Clause](LICENSES/BSD-3-Clause.txt). [Разрешение](LICENSE) явно охватывает SDK из v0.3.0. Для Android включите полный текст BSD в офлайн-уведомления APK. [Условия встраивания](LICENSING.ru.md).

Модуль `github.com/bropines/tailshare` требует Go 1.27.5 или новее. Корневой пакет обходится стандартной библиотекой. Приложение предоставляет транспорт, проверенную сетевую идентичность, хранилище доверия и интерфейс согласия. Зависимости от Tailscale находятся в отдельных приложениях.

## Опциональные функции ветки 1.0

| Задача | Что подключить |
| --- | --- |
| Расширения и MCP | [Реестр и ACL](extensions/README.md), [адаптер демона](agent/README.md), [команда stdio](cmd/tailshare-mcp/README.md) |
| Один владелец очереди | [daemon.Config.ExclusiveProfile](docs/daemon.md) |
| Повтор команды после потери ответа | [Access.IdempotentEnqueue и operation](docs/ipc.md) |
| Доступные команды и лимиты клиента | [Access.SessionInfo](docs/ipc.md) |
| Распределение соединений по скорости подтверждений | [routes.Policy.Adaptive и Config.OnBlockACK](docs/routes.md) |
| Переключение при потере сети | [Selector.SetNetwork](docs/routes.md) |
| Снижение нагрузки по запросу получателя | [Config.ReceiverFeedback на обоих устройствах](docs/resources.md) |
| Допуск тарифицируемых подключений | [Policy.Networks и SetAllowMetered](docs/routes.md) |

Эти возможности доступны в исходниках ветки. Для совместной проверки используйте [интеграционный тест](daemon/controls_test.go). Хост передаёт изменения сети, стоимости и теплового состояния через события ОС. При обновлении без новых настроек поведение сохраняется.

## Первая интеграция

Чтобы посмотреть полный обмен на одной машине, выполните `go run ./examples/loopback` из корня проекта. [Пример](examples/loopback/main.go) создаёт временные ключи и спрашивает согласие перед выдачей текста.

Для подключения проверенной ревизии SDK перед публикацией RC выполните в своём модуле

```sh
go get github.com/bropines/tailshare@1f0a5bce4c4ed160f1a2527ed879db8ee83b52d8
```

## Локальная зависимость

В модуле-потребителе рядом с каталогом `tailshare` добавьте в `go.mod` следующие строки. Путь задаётся относительно файла `go.mod` потребителя.

```go
require github.com/bropines/tailshare v0.0.0
replace github.com/bropines/tailshare => ../tailshare
```

Для `tailsocks/appctr/go.mod` путь на один уровень глубже — `../../tailshare`. Версия `v0.0.0` здесь служит для локальной разработки с `replace`. Публикация модуля не требуется.

## Запуск

В примере `Host` реализует приложение. Передайте отдельный приватный абсолютный каталог для каждого профиля и собственного узла. Хост заранее создаёт этот каталог и ограничивает доступ к нему. Входящий listener привязывайте только к нужному адресу. Код адаптера для установленного Tailscale находится в [desktop/network.go](desktop/network.go).

```go
package sharing

import (
    "context"
    "net"
    "path/filepath"

    "github.com/bropines/tailshare"
)

type Host interface {
    Dial(context.Context, string) (net.Conn, error)
    Identify(context.Context, net.Conn) (string, error)
    Pin(string) string
    Enqueue(tailshare.Event)
}

func Open(dir string, host Host) (*tailshare.Engine, string, error) {
    cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
    if err != nil {
        return nil, "", err
    }
    engine, err := tailshare.New(tailshare.Config{
        Certificate: cert,
        ReceiveDir:  filepath.Join(dir, "incoming"),
        Dial:        host.Dial,
        Identify:    host.Identify,
        Pin:         host.Pin,
        Event:       host.Enqueue,
    })
    if err != nil {
        return nil, "", err
    }
    return engine, tailshare.Fingerprint(cert), nil
}
```

`LoadIdentity` загружает ключ и сертификат из одного PEM или создаёт новый файл эксклюзивно с правами 0600. На Windows доступ определяется также ACL каталога. Не передавайте этот файл другому устройству. Сверяйте только отпечаток, который возвращает `Fingerprint`.

| Функция | Что обязан сделать хост |
| --- | --- |
| `Dial(ctx, peerID)` | Проверить профиль, получить актуальный адрес нужного устройства, установить TCP-соединение с портом `tailshare.Port`. Соблюдать отмену и сетевую политику |
| `Identify(ctx, conn)` | Определить стабильный ID по живому входящему соединению. Если личность неизвестна, вернуть ошибку |
| `Pin(peerID)` | Вернуть заранее проверенный SHA-256 листового сертификата в формате 64 строчных hex-цифр. Для неизвестного ID вернуть пустую строку |
| `Enqueue(event)` | Быстро передать неизменённое событие обработчику приложения. Не ждать пользователя и не вызывать методы движка синхронно |

Колбэки должны быть безопасны при конкурентных вызовах. События могут приходить под блокировкой движка. Ограничьте очередь событий, объединяйте частые сообщения прогресса и сохраняйте место для предложений и конечных состояний. Если приложение не может надёжно принять событие, приостановите приём из отдельной горутины. Возврат из колбэка `received` позволяет SDK подтвердить доставку.

Владение listener передаётся `Serve`. Вызов блокируется. Запускайте его один раз в собственной горутине и проверяйте возвращённую ошибку.

```go
func Listen(engine *tailshare.Engine, listener net.Listener) <-chan error {
    stopped := make(chan error, 1)
    go func() {
        defer close(stopped)
        stopped <- engine.Serve(listener)
    }()
    return stopped
}
```

Перед закрытием профиля отмените отправки, вызовите `engine.Close()` и дождитесь завершения `Serve`. Старый экземпляр повторно запустить нельзя. Поздние результаты вызовов сверяйте с поколением сессии. При отзыве ключа закройте текущую сессию, чтобы прекратить уже удостоверенные соединения. Сетевой адаптер должен возвращать обычный `net.Conn` с рабочими дедлайнами и возможностью прервать чтение через `Close`.

## Отправка и решение получателя

Методы отправки блокируют вызывающую горутину до результата. Запускайте их вне UI. Одна отправка требует решения на противоположном устройстве. `Probe` полезен для ручной проверки, предварительный вызов не обязателен.

```go
func SendReport(ctx context.Context, engine *tailshare.Engine, peer, path string) error {
    return engine.SendFile(ctx, peer, path, "report.pdf", "application/pdf")
}

func Decide(engine *tailshare.Engine, offer tailshare.Event, approved bool) error {
    if offer.Type != "offer" {
        return tailshare.ErrOffer
    }
    if approved {
        return engine.Accept(offer.ID)
    }
    return engine.Reject(offer.ID)
}
```

Вызовите `Decide` после явного выбора пользователя, отдельно для каждого предложения. Используйте ID из события, которое сейчас показано пользователю. Не доверяйте ID из внешнего намерения Android, имени узла или произвольного JSON.

| Метод | Назначение |
| --- | --- |
| `Probe(ctx, peerID)` | Взаимная проверка сертификатов и запрос готовности |
| `SendLink(ctx, peerID, url)` | [Разрешённые схемы](docs/P4.md), до 16 КиБ в UTF-8 |
| `SendText(ctx, peerID, text)` | Непустой UTF-8 без NUL, до 64 КиБ. Хост может по команде пользователя прочитать текст буфера |
| `SendFile(ctx, peerID, path, name, mime)` | Обычный файл по пути. Проверяется, что при открытии выбран тот же файл |
| `SendOpenFile(ctx, peerID, file, name, mime)` | Уже проверенный хостом `*os.File`. Чтение начинается с нуля, позиция меняется, файл закрывает вызывающая сторона |
| `SendOpenFilePrehashed(ctx, peerID, file, name, mime)` | Принудительно вычислить SHA-256 перед предложением только для этой отправки. Дескриптор остаётся у вызывающей стороны |
| `SendBatch(ctx, peerID, items)` | До 4096 элементов, общая публикация дерева |
| `Accept(id)`, `Reject(id)` | Однократное решение по локальному ID |
| `Cancel(id)` | Прервать входящий объект. Для исходящего отмените его контекст |

Файл должен поддерживать позиционирование. Не изменяйте его и не используйте тот же дескриптор параллельно. Если имя пустое, SDK берёт базовое имя файла. При пустом MIME он пытается определить тип по расширению. Для `image/*` создаётся предложение `image`. Клиент сам отвечает за проверку содержимого перед просмотром или экспортом.

## События

- `offer` содержит локальный `ID`, `PeerID`, `Kind` и `Total` в байтах. У файлов доступны `Name` и `MIME`. Поле `Size` сохранено для текста и ссылок. Содержимое недоступно до согласия.
- `hashing` приходит один раз перед полным предварительным чтением одиночного файла при переходе к старому протоколу или явном выборе этого режима. Событие содержит `Outgoing=true`, `Tag` из `WithTag`, `Total` и `Done=0`. У быстрого режима такого события нет.
- `progress` сообщает `Done` и `Total` для файла. При `Outgoing == true` это прогресс отправки, ID относится к исходящей операции. Последний байт в прогрессе ещё не подтверждает доставку.
- `received` содержит одно из полей `URL`, `Text`, `Path`. Путь указывает на проверенную приватную копию. Решение открыть, сохранить или скопировать принимает пользователь.
- `expired`, `cancelled` и `failed` закрывают соответствующее входящее состояние. После собственного успешного `Reject` уберите запрос из интерфейса самостоятельно. Исходящий итог возвращает метод отправки.

Различайте `ErrRejected`, `ErrExpired`, `ErrBusy`, `ErrOffer`, `ErrUntrusted`, `ErrClosed`, `ErrLink`, `ErrFile` и `ErrProtocol` через `errors.Is`. Возможны и ошибки транспорта, контекста, TLS и диска. Обрыв после отправки может означать потерю подтверждения. Не запускайте бесконечные автоматические повторы.

## Хранение и докачка

| Настройка | Значение по умолчанию |
| --- | --- |
| `ReceiveDir` | Пустая строка отключает входящие файлы и изображения |
| `MaxFileSize` | 1 ТиБ на файл при отправке и получении |
| `MaxInboxBytes` | 8 ГиБ на входящие, включая неполные копии |
| `OfferTTL` | 60 секунд, можно сократить |

Выделяйте отдельный каталог для SDK без сторонних файлов, ссылок и других писателей. Число записей проверяется при резервировании. При 4096 записях SDK отказывает в резервировании. Квота не гарантирует свободного места на носителе. Проверка выполняется при начале приёма файла, поэтому ошибка возможна и после согласия.

Полученный файл остаётся под именем `<локальный-ID>.bin`. Хост управляет его экспортом и удалением. SDK не удаляет готовые документы автоматически. При создании нового экземпляра старые частичные файлы формата `.<64 hex>.part` старше семи суток подлежат очистке. Краткие обрывы P4 обрабатывает внутри текущего вызова. После прерывания сеанса снова вызовите отправку того же файла с теми же удостоверенными сторонами. SDK заново проверит источник и запросит согласие, затем использует доступное смещение. Несовпадение контрольной суммы требует новой попытки с начала.

Состояние предложений и кеш повторов живут в памяти. Список заданий, история и политика повторов принадлежат хосту. См. [архитектуру](docs/architecture.md), [протокол](docs/protocol.md) и [пример Desktop](desktop/README.md).

## Дополнительные компоненты P3

Для локальной сети есть [отдельный адаптер LAN](docs/lan.md). Приложение само выбирает сетевой интерфейс и управляет временем работы. Используйте отдельную идентичность и проверенные отпечатки для LAN. При одном каталоге входящих параллельные движки внутри процесса учитывают зарезервированное место совместно. Не используйте один каталог из независимых процессов.

Для папок используйте SendBatch. Пример обхода выбранного каталога через os.Root находится в desktop/batch.go. QR, системные диалоги и доступ к буферу остаются у приложений. Для локального графического клиента можно посмотреть реализацию [команд через stdin/stdout](desktop/ui.go) и [сценарий двух процессов](tests/ui-lan.py). Это внутренний интерфейс одной версии фронтенда и приложения.

## Пакеты и управление передачей

```go
ctx = tailshare.WithTag(ctx, "queue-42")
err := engine.SendBatch(ctx, peerID, []tailshare.Item{
    {Name: "photos/empty", Dir: true},
    {Name: "photos/a.png", Path: first, MIME: "image/png"},
    {Name: "photos/b.png", Path: second},
})
```

Поле `Name` задаёт относительный путь с разделителем /. Для файлов хост может вместо `Path` передать `Open func() (*os.File, error)`. Каждый вызов, включая параллельные, должен возвращать новый проверенный дескриптор. SDK сам его закроет. Каталоги-родители создаются автоматически. Отдельная запись с `Dir` сохраняет пустые папки. Для пакета `Event.Kind == "batch"`, `Count` включает явно переданные каталоги, а `Path` в событии получения указывает на каталог с суффиксом .bin.

В `progress` поля `BytesPerSecond` и `ETASeconds` отражают оценочную скорость и оставшееся время. Исходящий `Tag` задаётся через WithTag, не пересылается и не заменяет ID. Положительное значение `Config.BytesPerSecond` ограничивает общий файловый трафик отправки движка. Для интерфейса используйте минимум 64 КиБ/с. `Config.MarkFile` позволяет поставить метку загрузки перед публикацией. Ошибка обработчика отменяет доставку.

Для входящего каталога требуется один владелец-процесс. Сначала займите адрес и порт, затем создавайте Engine. При запуске SDK восстанавливает контрольные точки и удаляет оставшиеся временные деревья. Не используйте каталог вне приложения. Удалять полученные файлы и экспортировать их нужно через доверенный локальный интерфейс.

## Потоки и разовые операции

В P5 `Config.MaxStreams` принимает 0 для автоматического режима или от 1 до `tailshare.StreamLimit` (32). В каждом направлении этот предел применяется отдельно к блокам файлов и к одноразовым потокам `SendStream`. При `MaxStreams=1` один файл и один стрим могут передаваться одновременно. Лимит скорости отдачи остаётся общим. [Согласование](docs/protocol.md) сохраняет совместимость с P4. Дополнительных фоновых потоков при отсутствии передач не создаётся.

`Config.OnDelivered(peerID)` сообщает об успешной записи ответа в сокет. Получатель с коротким временем жизни должен дождаться этого события после `received`, чтобы не закрыть соединение до записи подтверждения. Отправитель ещё может потерять ответ. Не используйте колбэк для привязки к конкретному объекту при параллельном приёме, поскольку в нём передаётся только ID узла. Повторный запрос завершения может вызвать его снова.

### Повторное использование соединений с P6

Для отправки нескольких блоков по одному mTLS-соединению задайте `Config.ValidateReuse func(context.Context, string, net.Conn) error`. Для каждого следующего блока хост должен проверить, что профиль, адрес и идентификатор получателя по-прежнему разрешены. Верните ошибку при изменении или невозможности проверки. Не читайте и не записывайте данные сокета в этой функции. Сетевые вызовы должны соблюдать контекст. Для LAN можно использовать `adapter.ValidateReuse`. Без функции отправитель по-прежнему вызывает Dial для каждого блока.

Принимающее приложение должно допускать повторные вызовы Identify для того же сокета. При выходе, смене профиля и отзыве доверия закрывайте движок. Сокеты между заданиями не разделяются. Параметр MaxStreams задаёт верхнюю границу для каждой из этих очередей, включая CLI с `--streams`. Реальная параллельность меняется в ходе передачи.

По умолчанию `SendFile` и `SendOpenFile` предлагают файл до полного чтения. После согласия SDK читает источник последовательно, вычисляет SHA-256 всего файла и отдельных блоков. Блоки отправляются параллельно. Для повтора используются те же байты. На докачке отправитель читает сохранённый префикс для итогового SHA-256 и отправляет только остаток. Получатель проверяет итоговый файл перед публикацией. Имя, размер и время модификации должны оставаться стабильными. Для Android SAF нужен обычный дескриптор с поддержкой позиционирования и точным размером. Для канала или неизвестной длины подготовьте локальную копию.

Каждый активный блок занимает до 4 МиБ. На движок одновременно выделяется до `min(MaxStreams + 2, 32)` таких буферов, на Android и iOS до четырёх. Это ограничение активных данных. Расход памяти процесса зависит также от пула, сборщика мусора и сетевого стека.

Установите `Config.DisableFastFiles=true`, чтобы всегда отправлять SHA-256 в предложении. Старый получатель v0.3.6 автоматически вызывает такой переход своим ответом на неизвестный маршрут. В этом режиме SDK держит до 1 МиБ хешей на передачу. Папки и пакеты по-прежнему используют предварительно проверенный манифест. См. [протокол](docs/protocol.md).

Для интерактивной отправки во время большого файла запустите вторую операцию с отдельным контекстом и тегом. Файлы до 256 КиБ получают приоритет при выдаче освободившегося слота. Для одного пакета сохраняется общее подтверждение и подготовка манифеста до предложения. Порядок выдачи слотов и ограничения измерений описаны в [протоколе](docs/protocol.md).

## Смешанные наборы и специальные режимы P7

```go
parts := []tailshare.Part{
    {Kind: "text", Value: "См. раздел про интеграцию"},
    {Kind: "position", Value: `{"url":"https://example.org/guide","page":7}`},
}
err := engine.SendBundle(ctx, peerID, []tailshare.Item{
    {Path: document, Name: "guide.pdf"},
}, parts)
```

Можно передать `nil` вместо файлов. Для ранней проверки используйте `tailshare.ValidateParts(parts)`. [Все форматы и ограничения](docs/content.md). Получатель видит `batch` и обрабатывает обычный каталог. Не помещайте секреты в набор, поскольку их хеши видны получателю ещё до согласия.

- `engine.SendWiFi(ctx, peerID, network)` принимает `tailshare.WiFi`. Для проверки JSON есть `tailshare.ParseWiFi(data)`. На принимающей стороне требуется `Config.AllowWiFi`, затем явное решение по предложению `wifi`. Только в событии `received` есть указатель `ev.WiFi`. Он исключён из JSON события. Не журналируйте сам объект, не храните его в истории, не подключайтесь без действия пользователя.
- `engine.SendStream(ctx, peerID, name, mime, size, reader)` читает ровно `size` байт после согласия. Хост отвечает за разблокировку чтения при отмене. У получателя задайте `Config.ConsumeStream func(context.Context, tailshare.Event, io.Reader) error` и отдельно подтвердите предложение. Вычитайте ровно `ev.Total` синхронно, поддержите отмену по контексту и не сохраняйте reader. Успех обработчика ещё не означает, что хеш совпал. Дождитесь `received`. При ошибке удалите или отбросьте результат. Для непрерывного эфира неизвестной длины этот режим не подходит.

Оба специальных режима по умолчанию выключены. При смене профиля и отзыве доверия сразу вызывайте Close. Изменение pin проверяется также на отсчётах прогресса потока. Подробности в [протоколе](docs/protocol.md).

## Partial v2

A new offer for the same source and authenticated peer still requires consent.
A compatible receiver advertises candidate blocks after acceptance. The sender
recomputes block hashes and the receiver checks its actual bytes before crediting
a block. Only missing or damaged blocks need a payload. Final SHA-256 verification
still covers every file. For a batch, select the same paths and unchanged manifest.
For fast single files keep the same name, size and modification time. Changing
hash mode starts a different partial. A manual LAN profile and a Tailscale profile
have separate identities. Auto can switch paths within one profile.

- Pause incoming with Engine.Cancel(id), outgoing with ordinary context cancellation.
  Restart with a new offer. Closing an engine also retains partials. A paused
  transfer is not an authorization to automatically resend a file.
- Explicit receiver cancellation uses Engine.CancelAndDiscard(id). For outgoing
  sends use ctx, discard := tailshare.WithDiscardOnCancel(parent). Call discard()
  only for a deliberate cancellation. Cancel the parent for a pause. A remote
  delete requires an active v2 session and connectivity. It is best effort.
- ListPartials(dir) lists idle v2 records. Use DiscardPartial(dir, key) for one
  or ClearPartials(dir) for idle downloads, including legacy file prefixes.
  Pass the same private absolute ReceiveDir to all calls. Both transport engines
  must share one process. Do not remove SDK cache files from a parallel sweeper.
  Older clients retain their original file-prefix protocol. No stream resume.
- A map contains local display metadata. The receiver checks the bitmap against
  disk and peer hashes again on retry. Crash recovery may repeat blocks since
  the last checkpoint. Idle records expire on inbox initialization after seven days.

## Optional APIs on the development branch

Hosts may set Config.LowPower for a two-stream limit per class and Config.Compression to negotiate [block compression](docs/codec.md). Both default to false. LowPower wins when both are set. Configure before New. Normal mTLS, pinning and final hash checks remain mandatory. Event.PayloadBytes, ReusedBytes, Window and Retries describe outgoing chunk progress and do not include protocol overhead. SendSnapshot takes an extra stable, private version string for repeat sends from recreated descriptors. Use a version bound to immutable content. It derives a resume hint only. The actual digest is verified independently.

[Drive](docs/drive.md) uses NewDrive(ctx, file, mapOfPeerIDsToPins) with an open descriptor. Set Config.Drive only on the explicit publisher. Give the reader the trusted ID via a private channel. Call engine.OpenDrive(ctx, id, peerIDs...) and use ReadAtContext, WriteRange or Fetch. CachedReader retains up to two verified extents in RAM. The caller supplies and protects output storage and discards failed staging writes. Stop the serving Engine to revoke future requests.

Android hosts can keep importing the root BSD SDK with no new dependencies. Do not copy the AGPL desktop QUIC module into Android by default. Keep handle ownership through completion, honor cancellation, configure eco at engine creation, and prompt for any new sharing mode. No mobile radio, clipboard, directory or foreground service is accessed by the SDK itself.

## Optional Drive catalogs

Use `PublishDrive(ctx, peer, fingerprint, items, ttl)` only after local folder selection and approval. Keep the checked Item.Open callbacks available through revocation. Keep the engine serving. Cancellation, expiration, StopDrive or replacement closes the dynamic publication. A separately configured static Drive remains independent. ListDrive returns portable display paths and opaque content IDs. Treat paths as untrusted display text. Request bytes with OpenDrive and verify complete exports against SHA256. See [Drive](docs/drive.md), [SmartReader](docs/cache.md) and the [Apple bridge](apple/README.md).

## Дополнительные ограничения по устройствам

Пакет `github.com/bropines/tailshare/acl` принимает [JSON версии 1](docs/acl.md). Передайте `policy.Allow` в `Config.Authorize` после успешного `policy, err := acl.Parse(data)`. При ошибке отклоните изменение или запретите обмен. Отсутствие обработчика сохраняет прежнее поведение. Для смены правил без перезапуска можно использовать atomic.Pointer[acl.Policy] и передать замыкание, читающее текущую политику. Обработчик вызывается конкурентно, включая проверки блоков. Он не должен изменять состояние передачи или выдавать согласие.

## Подготовка к 1.0

В рабочем дереве доступны [память и нагрев](docs/resources.md), [диагностика](docs/adaptive.md), [подготовка папок](docs/batch-preparation.md), [квитанции](docs/receipts.md), выборочный приём, повторное использование локальных блоков и очередь SDK. См. [памятку интегратора](docs/sdk-integration.md). Для использования этих API до публикации версии подключайте локальную копию исходников.

Отдельно доступны [фоновая служба](docs/daemon.md), [IPC](docs/ipc.md), [локальный транспорт](docs/local-ipc.md), [клиент на C](docs/c-abi.md) и [несколько путей](docs/routes.md). Эти компоненты включены в [BSD-3-Clause](LICENSE). У дополнительного транспорта QUIC отдельная лицензия AGPL-3.0-only. Прямой импорт корневого пакета не подключает их.

### Интеграция для клиентов

- Для Go используйте корневой пакет. Подключайте [общие бюджеты](docs/resources.md) и [кеш блоков](docs/cas.md) отдельно для нужных профилей.
- Для процесса с собственным движком доступны [Embedded ABI v1](docs/embedded.md) и примеры для C, Python, Kotlin/JNI, Swift, Rust и .NET.
- Для нескольких окон используйте один демон и [локальный IPC](docs/local-ipc.md). [TypeScript](bindings/c/typescript/README.md) получает авторизованный адаптер от хоста.
- [Совместимость и диагностика](docs/sdk-contract.md) описывают версии форматов, обработку ошибок, проверку API и команду doctor.
