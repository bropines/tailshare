# Standalone Android preview · Отдельный клиент Android

The standalone app keeps the identity and inbox in app-private storage. Settings include paired addresses, public fingerprints, optional ACL rules and received filenames. User exports persist outside the app. Uninstalling the app removes its private files. Revoke its pairing on the other devices too.

У отдельного клиента свой ключ и собственная папка входящих в закрытом каталоге приложения. Настройки содержат адреса и отпечатки сопряжённых устройств, правила ACL и имена полученных файлов. При удалении приложения экспортированные копии остаются. Отзовите сопряжение на других устройствах.

Android Share creates a local draft. No recipient is chosen automatically.
Content from pipes may be copied into an unlinked temporary file while the
app prepares the transfer. Sending an inbox item through the Android chooser
grants the chosen app read access to that file. The recipient may keep a copy.

Системная команда «Поделиться» создаёт черновик без выбранного получателя.
Для потоковых источников возможна временная копия на время отправки.
При передаче из входящих выбранное приложение получает право читать один
файл и может сохранить его копию.
