<div align="center">

# TailShare

[English](README.md) · **Русский**

**Передавайте файлы, папки, фотографии, текст и ссылки между своими устройствами.**

[Установка](docs/install.ru.md) · [Начать](#первый-обмен) · [Клиенты](#клиенты) · [CLI](desktop/CLI.md) · [Go SDK](SDK.md) · [Примеры](examples/README.md) · [Документация](docs/README.md)

</div>

**[Скачать 1.0.0-beta.1](https://github.com/bropines/tailshare/releases/tag/v1.0.0-beta.1)** · `go get github.com/bropines/tailshare@v1.0.0-beta.1`

[Ветка разработки · дополнительные возможности и команды](docs/one.md) · [Отдельный клиент Android](android/README.md) · [Права устройств](docs/acl.md) · [Управление передачами через MCP](docs/mcp-desktop.md)

**MCP на компьютере включается по желанию.** В Windows, GNOME и macOS можно открыть доверенному локальному клиенту счётчики передач на один сеанс. Права на отправку, приём и управление очередью выдаются отдельно. Каждое право сразу открывает соответствующий список. Действия вы подтверждаете в TailShare, файл выбираете сами.

TailShare работает поверх уже установленного Tailscale или напрямую в локальной сети. На Android он встраивается в TailSocks и принимает данные даже в режиме **только SOCKS без TUN**. На компьютере второй VPN-демон не нужен.

| При отправке | При получении |
| --- | --- |
| Ссылки и небольшие файлы могут пройти раньше большой передачи | Получатель видит отправителя и решает, принять ли предложение |
| К файлам можно добавить подпись и ссылку | Получатель увидит их как отдельные текстовые файлы в том же каталоге |
| Папка передаётся вместе с вложенными и пустыми каталогами | Одно подтверждение на весь пакет, контроль целостности по SHA‑256 |
| После короткого обрыва недостающие блоки отправляются повторно | Ссылки и файлы открываются только по действию пользователя |

## Клиенты

| Платформа | Интерфейс | Как запустить |
| --- | --- | --- |
| [Windows](docs/windows.md) | Rust, egui и системный трей | Установите приложение или распакуйте [portable ZIP](https://github.com/bropines/tailshare/releases/latest/download/TailShare-Portable-x64.zip) целиком, оставьте `TailShare.portable` рядом с EXE и откройте `tailshare.exe` |
| [Браузер](docs/web.md) | Локальная страница для текста и ссылок | `tailshare web` либо «Открыть в браузере» из трея Windows |
| [Android](docs/integration.md) | В составе TailSocks | В сборке с интеграцией откройте **Настройки → Общий доступ → TailShare** |
| [Linux](linux/README.ru.md) | GTK 4 и libadwaita | [Сборка пакета GNOME](linux/build.sh) для x86‑64 |
| [macOS](macos/README.md) | SwiftUI | Соберите приложение на Mac для Apple Silicon или Intel |
| [Терминал](desktop/CLI.md) | Команды, JSON, stdin/stdout | Соберите Go-клиент по инструкции ниже |

<table>
<tr><td width="33%"><a href="docs/screens/windows-fluent-list.png"><img alt="Отправка в Windows" src="docs/screens/windows-fluent-list.png"></a></td><td width="33%"><a href="docs/screens/linux-progress.png"><img alt="Передача и проверка в GNOME" src="docs/screens/linux-progress.png"></a></td><td width="33%"><a href="docs/screens/macos-send.png"><img alt="Окно отправки на macOS" src="docs/screens/macos-send.png"></a></td></tr>
<tr><th>Windows</th><th>GNOME</th><th>macOS</th></tr>
</table>

В предпросмотре egui для Windows и на снимках других клиентов показаны демонстрационные данные. С версии 0.3.1 в настольных клиентах и браузере можно выбрать русский или английский язык. Каталог `dist` создаётся локально при сборке.

## Отправка из файлового менеджера

| Платформа | Как открыть выделение в TailShare |
| --- | --- |
| [Проводник](docs/windows.md#отправка-из-проводника) | После `tailshare.exe shell install` используйте «Отправить → TailShare» или пункт для отдельного файла и папки |
| [GNOME Files](linux/README.ru.md) | После `python3 file_manager.py install` используйте «Открыть с помощью» или сценарий Nautilus |
| [Finder](macos/README.md) | «Службы → Отправить через TailShare…» или «Открыть с помощью» |

В Windows «Выбрать получателя…» открывает диалог проверки. Нажатие на имя сопряжённого устройства в подменю TailShare сразу отправляет выбранный файл или папку вместе со скрытыми файлами. Получатель по-прежнему подтверждает приём.

## Попробовать за минуту

Для демо достаточно Go 1.27.5. Два участника обменяются текстом через loopback. Установка Tailscale и доступ к другим устройствам не нужны.

```sh
git clone https://github.com/bropines/tailshare.git
cd tailshare
go run ./examples/loopback
```

Ответьте `y`, чтобы принять сообщение. Нажмите Enter, чтобы отклонить. [Код демо](examples/loopback/main.go) показывает, как создать два экземпляра SDK, закрепить ключи и обработать согласие.

## Первый обмен

Соберите клиент из корня репозитория. [Модуль desktop](desktop/go.mod) требует Go 1.27.5. Версия Go для SDK ниже.

**Windows · PowerShell**

```powershell
cargo build --locked --release --manifest-path rust-ui/Cargo.toml --target-dir dist/cargo
Copy-Item dist/cargo/release/tailshare-ui.exe dist
go -C desktop build -trimpath -o ../dist/tailshare.exe .
.\dist\tailshare.exe
```

**Linux и macOS · терминал**

```sh
go -C desktop build -trimpath -o ../dist/tailshare .
./dist/tailshare listen
```

1. **Подключитесь.** Запустите Tailscale на компьютере и SOCKS в TailSocks на телефоне. Включите обмен через TailShare. Для сети без Tailscale на компьютере используйте [отдельный режим LAN](docs/lan.md).
2. **Сверьте оба устройства.** В Windows откройте «Сопряжение». Отсканируйте QR-код телефоном, затем загрузите QR телефона в Windows или введите ID и отпечаток вручную. В консоли используйте [команды peers и pin](desktop/README.md#первый-обмен-в-консоли).
3. **Отправьте ссылку.** Выберите получателя, нажмите «Проверить», затем отправьте `https://example.org/`. Подтвердите приём на другом устройстве.

В режиме Tailscale политика сети и локальный firewall должны разрешать входящий TCP 28116 между выбранными устройствами. Для передачи в обе стороны проверьте оба направления. Не открывайте порт в интернет. Никому не передавайте файл `identity.pem`.

## Автоматизация

После сопряжения выберите идентификатор из `peers`. Один вызов `send` выдаёт одну квитанцию JSON. Прогресс идёт в stderr.

```sh
./dist/tailshare peers
PEER='PHONE_ID'
./dist/tailshare probe --peer "$PEER" --timeout 15s
./dist/tailshare send --peer "$PEER" --progress file README.md
printf 'Привет с ноутбука!\n' | ./dist/tailshare send --peer "$PEER" text -
```

[Python и PowerShell](examples/README.md) · [Приём в файл или stdout](desktop/CLI.md#разовый-приём) · [Управление процессом через NDJSON](desktop/CLI.md#длительный-сеанс-ndjson)

## Лимиты и совместимость

[Типы данных и смешанные наборы](docs/content.md)

- **8 ГиБ** — стандартная квота входящих. Перед большой передачей увеличьте её на получателе. Для экспорта копии понадобится дополнительное место.
- **1 ТиБ** — предел файла или пакета. В одном дереве до 4096 объектов, включая каталоги.
- **4 МиБ** — размер полного блока. Число одновременных запросов меняется автоматически в пределах 1–32. Верхний предел можно уменьшить.
- **10 ГиБ** переданы в обе стороны между Windows и Android с принудительным обрывом соединений. [Замеры и ограничения WSA](docs/P6-validation.md) описывают условия опыта.
- Клиенты используют собственный протокол с взаимной проверкой TLS. [Эксперимент с LocalSend](experiments/localsend/README.md) запускается отдельно.

## Для разработчиков

```sh
go get github.com/bropines/tailshare@v0.3.7
```

Выполняйте эту команду в модуле своего приложения. Корневой SDK использует только стандартную библиотеку Go. Приложение предоставляет транспорт, сопоставление соединений с устройствами, политику доверия и интерфейс согласия.

[Встраивание SDK](SDK.md) · [Архитектура](docs/architecture.md) · [Протокол](docs/protocol.md) · [Интеграция Android](docs/integration.md) · [Сборка и тестирование](CONTRIBUTING.md)

## Лицензии и правила проекта

[SDK, daemon, IPC, Multipath, C ABI, Extensions API, Agent, MCP · BSD-3-Clause](LICENSES/BSD-3-Clause.txt) · [Приложения · AGPL-3.0-only](LICENSES/AGPL-3.0-only.txt)

[Разрешение правообладателя](LICENSE) распространяется и на Go SDK из v0.3.0, v0.3.1 и v0.3.2. См. [условия встраивания и поставки](LICENSING.ru.md), [атрибуцию](NOTICE) и [лицензии зависимостей](THIRD_PARTY.md).

[Конфиденциальность](PRIVACY.md) · [Безопасность](SECURITY.md) · [Поддержка](SUPPORT.md) · [Разработка](CONTRIBUTING.md) · [Правила общения](CODE_OF_CONDUCT.md) · [Изменения](CHANGELOG.md)
