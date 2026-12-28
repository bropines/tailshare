# Подготовка настольного релиза

Это инструкция по сборке. Команды не создают тег, не публикуют релиз и не меняют зарегистрированные приложения. Выберите чистый коммит для всех платформ. В примерах замените `X.Y.Z` на одну и ту же версию, включая версию комплекта в `macos/Info.plist`. В статусе сборки Go не должно быть суффикса `-dirty`.

## Пакеты

1. В Linux с Go из `desktop/go.mod` запустите `sh desktop/build.sh && sh linux/build.sh`. Нужны GNU tar и sha256sum. Получится `dist/tailshare-linux-amd64-gnome.tar.gz`.
2. Выполните `sh rust-ui/build.sh` с Rust для x86_64-pc-windows-gnu, MinGW и zip. Для публичной сборки подпишите оба EXE Authenticode, перепакуйте их без вложенного каталога и обновите `dist/SHA256SUMS.windows` командой `(cd dist && sha256sum TailShare-windows-amd64.zip > SHA256SUMS.windows)`. Перенесите архив и манифест вместе на Windows.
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
# В dist/release также положите THIRD-PARTY-NOTICES.zip с лицензиями зависимостей.
# Используйте тот же архив Windows и SHA256SUMS.windows, что и для сборки мастера.
python3 installer/portable.py dist dist/release
python3 installer/prepare.py vX.Y.Z dist/release
(cd dist/release && sha256sum -c SHA256SUMS.install)
sh installer/test.sh dist/release
```

Последняя команда рассчитана на Linux с установленными зависимостями GNOME. На Windows проверьте `& .\dist\release\install.ps1 -SourceDir .\dist\release -VerifyOnly`. Для разработки одного пакета можно добавить `--partial` к `prepare.py` и использовать только локальную установку. Не публикуйте частичный комплект. Встроенные URL требуют полного совпадения тега, регистра и имени актива.

Перед публикацией нужны решение о лицензии проекта, проверка лицензий зависимостей и уведомлений, подписей, прав установки, удаления и сохранения данных. Протестируйте обе темы мастера на Windows 10 и 11. Проверьте все девять файлов комплекта, подпишите манифест и подготовьте способ проверки подписи через независимый канал. После отдельного решения о публикации приложите к релизу четыре пакета, `install.sh`, `install.ps1`, `SHA256SUMS.install` и подпись манифеста. Проверьте [команды установки](install.md) с опубликованного тега. Никаких ключей или локальных настроек в релизе.
