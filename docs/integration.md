# Подключение TailShare к TailSocks

Go SDK · [BSD-3-Clause](../LICENSES/BSD-3-Clause.txt). [Разрешение](../LICENSE) явно охватывает SDK из v0.3.0. Для Android включите полный текст BSD в офлайн-уведомления APK. [Условия встраивания](../LICENSING.ru.md).

SDK импортируется как `github.com/bropines/tailshare`. Пакет `internal/core` закрыт для приложений. Android-адаптер и интерфейс Kotlin находятся в репозитории TailSocks. Второй процесс Tailscale для SDK не нужен.

## Зависимость

С `appctr` проверена версия P6 `v0.0.0-20261228071719-23632125682e`. Для проверки опубликованной зависимости отключите локальное рабочее пространство переменной `GOWORK=off` и убедитесь, что в go.mod отсутствует локальный replace для TailShare.

Для локальной разработки расположите оба проекта рядом. В `tailsocks/appctr` используйте `go.work.example`. Сохраните существующий go.work, если он уже настроен. Для временного переключения на соседнюю копию без перезаписи файлов проекта можно выполнить следующие команды из `appctr`.

```sh
test -e go.work || cp go.work.example go.work
go list -m github.com/bropines/tailshare
go test -ldflags=-checklinkname=0 -run Share .
```

Для независимой сборки укажите проверенный полный SHA коммита TailShare в REV. Выполните в том же модуле и проверьте изменения go.mod и go.sum перед фиксацией.

```sh
export GOWORK=off
go mod edit -dropreplace=github.com/bropines/tailshare
go get "github.com/bropines/tailshare@${REV:?set REV to a reviewed commit}"
go list -m github.com/bropines/tailshare
go test -ldflags=-checklinkname=0 -run Share .
```

Пересоберите AAR и затем APK. Изменение Go-файлов без обновления AAR не обновит ядро в приложении.

## Граница адаптера

1. В `appctr/run.go` привяжите запуск к жизненному циклу текущего демона. В `appctr/tailshare.go` функции shareStart, shareSwitch, shareBackendChanged и shareRelease управляют сессией. Сверяйте StableNodeID, состояние Running, режим без TUN и явное включение обмена. При смене профиля закрывайте старую сессию вместе с listener и контекстом.
2. Создайте сертификат и хранилище в приватной области no-backup текущего профиля и узла. Используйте подтверждённые отпечатки только для соответствующего ID. После изменения доверия пересоздайте сессию. Не передавайте ключ в Kotlin.
3. В `appctr/tailshare_transport.go` исходящий dial разрешает ID через LocalAPI и обращается к TCP 28116 через SOCKS демона на loopback. При ошибке SOCKS завершайте операцию. Для входящих соединений нужен маршрут от userspace-стека демона на 127.0.0.1:28116. В identify проверяйте исходный узел через loopbackCaller и LocalAPI. Адрес 127.0.0.1 сам по себе ничего не говорит об отправителе. Проверьте конфликты порта, разрешения tailnet и строгий режим.
4. В `appctr/tailshare.go` передайте Dial, Identify, Pin, Event и ReceiveDir в Config. Для повторного использования соединений укажите ValidateReuse. Сравните текущий адрес пира с тем, на который SOCKS открывал соединение, и проверьте активный профиль перед каждым блоком. MaxStreams задаёт верхний предел на направление для каждого Engine. Для LAN используется отдельная сессия с отдельным доверием в `tailshare_lan.go`. Правила квоты и скорости находятся в `tailshare_limits.go`.
5. Свяжите SetShareDelegate с Kotlin через короткий обработчик событий и очередь. Обновляйте состояние через ShareStateJSON. Для проверки используйте ShareProbe. Решение пользователя передавайте через ShareAccept или ShareReject с ID предложения. Содержимое открывайте только по отдельному действию.
6. В Kotlin см. `core/TailShare.kt`, `TailSharePair.kt`, `TailShareFiles.kt`, `TailShareFolder.kt` и `TailscaledService.kt`. В UI точки входа находятся в SettingsSharing, PeerDetailsPage и TailShareActivity. Для SAF подготовьте неизменяемый снимок. Передайте UUID и метаданные через `appctr/tailshare_files.go`. Учитывайте место и для снимка, и для сохранённой копии. Привяжите отмену к заданию и профилю.

## Приёмка

- Проверить запуск и остановку при смене аккаунта, выходе и отключении SOCKS. Убедиться в отсутствии системного обходного маршрута.
- С выключенным LAN проверить probe, ссылку, отказ и повторное предложение в обе стороны со штатным Windows-клиентом. Проверить отказ при другом отпечатке.
- Временно выставить квоту выше размера контрольного файла. Прервать только его соединения. Сверить прогресс после восстановления, итоговый размер и SHA-256 в обе стороны. Вернуть тестовые настройки.
- Для стороннего приложения реализовать тот же контракт [SDK](../SDK.md) или использовать [stdio](../desktop/CLI.md). Отдельно проверить поведение при медленном чтении stdout и аварийном завершении дочернего процесса.

При локальном replace добавьте `sdk.resolve("internal/core")` в список каталогов задачи `verifyGoBridgeFresh` в `app/build.gradle.kts`. Проверки времени изменения только корня SDK и lan после переноса реализации в подпапку недостаточно. Для закреплённой версии учитывайте изменения appctr/go.mod и go.sum.
