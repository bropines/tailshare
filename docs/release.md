# Подготовка настольного релиза

Это инструкция по сборке. Команды не создают тег, не публикуют релиз и не меняют зарегистрированные приложения. Выберите чистый коммит для всех платформ. Для кандидата в релиз используйте `1.0.0-rc.2` вместо `X.Y.Z`, тег `v1.0.0-rc.2`. В обоих plist Apple оставьте числовую версию `1.0.0` и номер сборки `15`. Для Python эквивалентная версия — `1.0.0rc2`. В статусе сборки Go не должно быть суффикса `-dirty`.

## Контроль версии и состава

Из чистого checkout выполните команды с Python 3.11+. Передайте ожидаемый тег явно. На всех системах сравните результат `git rev-parse HEAD`. Не используйте пакеты из рабочего каталога с локальными правками.

```sh
test -z "$(git status --porcelain)"
python3 installer/check_version.py v1.0.0-rc.2
python3 -m unittest discover -s installer
git rev-parse HEAD
```

Сверка охватывает SOURCE.txt, CLI, веб-интерфейс, Android, Rust UI, macOS, MCP и версии Python, Rust и .NET встраиваемого движка. В Windows мастер проверяет переданную версию по SOURCE.txt из TailShare-Legal.zip. После установки вызовите `tailshare --version` и сравните версию и ревизию со сборкой.

## Пакеты

1. В Linux с Go из `desktop/go.mod` запустите `sh desktop/build.sh && sh linux/build.sh`. Нужны GNU tar и sha256sum. Получится `dist/tailshare-linux-amd64-gnome.tar.gz`.
2. Выполните `sh rust-ui/build.sh && python3 installer/legal.py dist` с Rust для x86_64-pc-windows-gnu, MinGW и zip. Для публичной сборки подпишите оба EXE Authenticode, перепакуйте их без вложенного каталога и обновите `dist/SHA256SUMS.windows` командой `(cd dist && sha256sum TailShare-windows-amd64.zip > SHA256SUMS.windows)`. Перенесите архив, манифест и `TailShare-Legal.zip` вместе на Windows.
3. В PowerShell укажите путь к ISCC из Inno Setup 6.7+. Мастер использует [WizardStyle modern dynamic](https://jrsoftware.org/inno-setup/documentation/topic_setup_wizardstyle.htm). Подпишите итоговый `TailShare-Setup-x64.exe` перед расчётом хешей. Тестовый мастер имеет отдельный идентификатор, не создаёт ярлыки, записи удаления или команды Проводника.

```powershell
.\installer\build.ps1 -Version X.Y.Z -ISCC 'C:\Tools\Inno\ISCC.exe'
.\installer\build.ps1 -Version X.Y.Z -ISCC 'C:\Tools\Inno\ISCC.exe' -SmokeTest
.\installer\test.ps1
```

4. На Mac с Xcode выполните `sh macos/test.sh && sh installer/build-macos.sh` из чистого каталога. Это создаёт два тестовых архива. GitHub Actions проверяет тот же путь и сохраняет их на семь дней. По умолчанию подпись ad hoc. Для публичной поставки используйте [инструкции macOS](../macos/README.md) и Developer ID, проверьте подписи вложенных компонентов, нотарификацию и прикрепление билета, заново упакуйте каждую подписанную программу через `ditto -c -k --keepParent`. Проверьте запуск на чистой системе. Не выдавайте артефакты CI за нотарифицированные.
5. Если распространяются системные расширения, проверьте их регистрацию и подпись отдельно. В тестовый мастер Windows не включены сертификаты, Developer Mode, Share Target, автозапуск, перенос старого профиля или установка Tailscale.

## Сборка комплекта

Поместите в новый каталог `dist/release` четыре готовых пакета для установщиков с именами из `installer/prepare.py`. Исключите тестовый установщик. Из корня репозитория выполните следующие команды с Python 3.11+.

```sh
# Сверьте версии, SOURCE.txt, ссылки веб-клиента и проверенный SHA-256 в legal.py.
# Используйте Python 3.11+ для упаковки исходников и локальные кеши Go и Cargo.
cp third_party/THIRD-PARTY-NOTICES.zip dist/release/
python3 installer/check_licenses.py --archive dist/release/THIRD-PARTY-NOTICES.zip
python3 installer/source_bundle.py dist/release
# Используйте тот же архив Windows и SHA256SUMS.windows, что и для сборки мастера.
python3 installer/portable.py dist dist/release
python3 installer/prepare.py vX.Y.Z dist/release
(cd dist/release && sha256sum -c SHA256SUMS.install)
sh installer/test.sh dist/release
```

Последняя команда рассчитана на Linux с установленными зависимостями GNOME. На Windows проверьте `& .\dist\release\install.ps1 -SourceDir .\dist\release -VerifyOnly`. Для разработки одного пакета можно добавить `--partial` к `prepare.py` и использовать только локальную установку. Не публикуйте частичный комплект. Встроенные URL требуют полного совпадения тега, регистра и имени актива.

Перед публикацией проверьте условия поставки, лицензии зависимостей и уведомления, подписи, права установки, удаление и сохранение данных. Протестируйте обе темы мастера на Windows 10 и 11. Проверьте все десять файлов комплекта, подпишите манифест и подготовьте способ проверки подписи через независимый канал. После отдельного решения о публикации приложите к релизу четыре установочных пакета, portable, исходники, THIRD-PARTY-NOTICES.zip, `install.sh`, `install.ps1`, `SHA256SUMS.install` и подпись манифеста. Проверьте [команды установки](install.md) с опубликованного тега. Никаких ключей или локальных настроек в релизе.

## Отдельная поставка MCP

Прокси не входит в стандартный установщик или portable. Подготовьте пустую папку рядом с `dist/release`. Утилита создаёт шесть архивов под Windows, Linux и macOS (Darwin), каждый для amd64 и arm64. Ограничить набор можно повторяемым параметром `--target windows-amd64`. В каждом архиве находятся прокси, инструкция, BSD, уведомления локального транспорта и документы Go. Профили и ключи в архив не входят.

```sh
python3 installer/package_mcp.py dist/mcp
(cd dist/mcp && sha256sum -c SHA256SUMS.mcp)
go -C cmd/tailshare-mcp test -count=1 ./...
```

На macOS используйте `shasum -a 256 -c SHA256SUMS.mcp`. Подпишите отдельный манифест после окончательной упаковки. В случае подписания самих бинарников пересоберите соответствующие ZIP с подписанными файлами и пересчитайте SHA-256. Для пробной сессии положите прокси рядом с настольным Go-клиентом или укажите его абсолютный путь в JSON временной сессии. На macOS оставьте подписанный пакет приложения неизменным. См. [подключение и ограничения](../cmd/tailshare-mcp/README.md).

## Прогоны перед бета-релизом

- Windows x64. Проверьте `installer/test-bootstrap.ps1 -Dist .\dist\release` на локальном комплекте. Сценарий подменяет запуск мастера и не устанавливает приложение. Отдельно выполните испытание мастера со SmokeTest в изолированной системе. Убедитесь, что маркер portable сохраняет профиль в Data, повторная установка не прерывает запущенную идентичную версию и обновление ждёт закрытия старой.
- Linux amd64. Прогон `installer/test.sh` использует временный HOME. Он проверяет повреждённый архив, конфликт с существующим файлом, установку, повторную установку, откат и удаление. Для проверки обновления с прошлого релиза используйте один и тот же путь установки.
- macOS. Запустите macOS package check из проверяемой ревизии для обоих архивов. Проверьте обе архитектуры на соответствующих системах, подписи и результаты установки и удаления с временным HOME. Для кандидата в релиз используйте явные ссылки на тег. Признак Pre-release и отсутствие обновления канала latest проверьте отдельно перед публикацией.

## Лицензии и соответствующие исходники

Перед публикацией пройдите проверку по [условиям поставки](../LICENSING.ru.md). Для каждой платформы зафиксируйте точную ревизию, зависимости и инструменты сборки. Из чистого корня выполните

```sh
reuse lint
python3 installer/check_licenses.py --archive dist/release/THIRD-PARTY-NOTICES.zip
tar -tzf dist/release/TailShare-Source.tar.gz | head
```

- [ ] Сверьте архив с составом бинарников. Дополните исходниками нужных зависимостей, патчами, скриптами сборки и установки, инструкциями и сведениями об установке, когда они требуются. Сам по себе `git archive` не включает внешние зависимости.
- [ ] Проверьте сборку из подготовленных исходников и отсутствие секретов. Проверьте строку TailShare-Source.tar.gz в SHA256SUMS.install.
- [ ] Включите `LICENSE`, `LICENSES/`, `third_party/`, `NOTICE`, сведения об изменениях, гарантиях и доступе к исходникам в каждую поставку. Доставляйте применимые сторонние уведомления и тексты также при тихой установке. Проверьте фактическое содержимое распакованного пакета. Проверьте TailShare-Legal.zip рядом с EXE, в пакете Linux и внутри Contents/Resources на macOS.
- [ ] Разместите рядом с бинарниками заметную бесплатную ссылку на соответствующие исходники этой сборки. Для модифицированных версий с удалённым сетевым взаимодействием проверьте доступность предложения исходников пользователям согласно разделу 13 AGPL. Не раскрывайте URL с токеном веб-сессии.
- [ ] Убедитесь, что документы доступны из чистого публичного checkout. Не переписывайте существующие теги. Для прошлых версий SDK приложите отдельное [разрешение](../LICENSE) с точной ревизией.

Проверка архива сопоставляет имена и индексы. Отдельно просмотрите необходимые тексты, лицензии инструментов сборки, шрифтов, системных расширений и сгенерированных файлов.

## Архив соответствующих исходников

Архив уведомлений хранится в `third_party/THIRD-PARTY-NOTICES.zip`. Перед упаковкой `legal.py` проверяет SHA-256. При смене зависимостей заново подготовьте уведомления и обновите контрольную сумму.

The source archive includes the tracked tree, the source commit in `REVISION`, the reviewed notices, Go module sources in file proxy layout and original compressed Rust crates for Windows and the Linux cross-build host. Use the versions in `desktop/go.mod` and `rust-ui/Cargo.lock`. From the extracted TailShare directory, set `export GOWORK=off GOPROXY="file://$PWD/dependencies/go"` before running `sh desktop/build.sh`. With a populated crates.io index, copy the files from `dependencies/crates/` into the matching Cargo registry cache and run `cargo build --offline --locked --release --target x86_64-pc-windows-gnu` in `rust-ui`. A normal online Cargo build also verifies the locked checksums. System SDKs, compilers and registry indexes are separate prerequisites.
