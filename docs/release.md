# Подготовка настольного релиза

Это инструкция по сборке. Команды не создают тег, не публикуют релиз и не меняют зарегистрированные приложения. Выберите чистый коммит для всех платформ. В примерах замените `X.Y.Z` на одну и ту же версию, включая версию комплекта в `macos/Info.plist`. В статусе сборки Go не должно быть суффикса `-dirty`.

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

Поместите в новый каталог `dist/release` четыре готовых пакета для установщиков с именами из `installer/prepare.py`. Исключите тестовый установщик. Из корня репозитория выполните следующие команды с Python 3.10+.

```sh
# Сверьте версии, SOURCE.txt, ссылки веб-клиента и проверенный SHA-256 в legal.py.
# Используйте Python 3.11+ для упаковки исходников и локальные кеши Go и Cargo.
cp dist/THIRD-PARTY-NOTICES.zip dist/release/
python3 installer/check_licenses.py --archive dist/release/THIRD-PARTY-NOTICES.zip
python3 installer/source_bundle.py dist/release
# Используйте тот же архив Windows и SHA256SUMS.windows, что и для сборки мастера.
python3 installer/portable.py dist dist/release
python3 installer/prepare.py vX.Y.Z dist/release
(cd dist/release && sha256sum -c SHA256SUMS.install)
sh installer/test.sh dist/release
```

Последняя команда рассчитана на Linux с установленными зависимостями GNOME. На Windows проверьте `& .\dist\release\install.ps1 -SourceDir .\dist\release -VerifyOnly`. Для разработки одного пакета можно добавить `--partial` к `prepare.py` и использовать только локальную установку. Не публикуйте частичный комплект. Встроенные URL требуют полного совпадения тега, регистра и имени актива.

Перед публикацией проверьте условия поставки, лицензии зависимостей и уведомления, подписи, права установки, удаление и сохранение данных. Протестируйте обе темы мастера на Windows 10 и 11. Проверьте все десять файлов комплекта, подпишите манифест и подготовьте способ проверки подписи через независимый канал. После отдельного решения о публикации приложите к релизу четыре пакета, `install.sh`, `install.ps1`, `SHA256SUMS.install` и подпись манифеста. Проверьте [команды установки](install.md) с опубликованного тега. Никаких ключей или локальных настроек в релизе.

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

При сборке v0.3.3 используется проверенный набор уведомлений из v0.3.2. Сохраните его в `dist/THIRD-PARTY-NOTICES.zip` перед сборкой. Если файла нет, `legal.py` скачивает его с GitHub и проверяет SHA-256. При смене зависимостей заново подготовьте уведомления и обновите контрольную сумму.

The source archive includes the tracked tree, the source commit in `REVISION`, the reviewed notices, Go module sources in file proxy layout and original compressed Rust crates for Windows and the Linux cross-build host. Use the versions in `desktop/go.mod` and `rust-ui/Cargo.lock`. From the extracted TailShare directory, set `export GOWORK=off GOPROXY="file://$PWD/dependencies/go"` before running `sh desktop/build.sh`. With a populated crates.io index, copy the files from `dependencies/crates/` into the matching Cargo registry cache and run `cargo build --offline --locked --release --target x86_64-pc-windows-gnu` in `rust-ui`. A normal online Cargo build also verifies the locked checksums. System SDKs, compilers and registry indexes are separate prerequisites.
