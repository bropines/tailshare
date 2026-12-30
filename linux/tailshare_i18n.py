"""Language preference shared by the GTK app and its standalone installer."""
import os
from pathlib import Path
import re
import tempfile


OPTIONS = ("system", "en", "ru")


def system_language(env=None):
    if env is None:
        env = os.environ
    # GNOME can supply an ordered list of preferred UI languages.
    locale = (env.get("LANGUAGE") or env.get("LC_ALL") or env.get("LC_MESSAGES")
              or env.get("LANG") or "C")
    return "ru" if re.split(r"[_:.@-]", locale.lower(), maxsplit=1)[0] == "ru" else "en"


def language_path():
    root = Path(os.environ.get("XDG_CONFIG_HOME") or Path.home() / ".config")
    return root / "io.github.bropines.TailShare" / "language"


def load_choice():
    try:
        with language_path().open(encoding="ascii") as f:
            value = f.read(16).strip()
    except (OSError, UnicodeError):
        return "system"
    return value if value in OPTIONS else "system"


def save_choice(choice):
    if choice not in OPTIONS:
        raise ValueError(choice)
    save_preference(language_path(), choice)


def load_drive():
    try:
        with language_path().with_name("drive").open("rb") as f:
            return f.read(3) == b"1\n"
    except OSError:
        return False


def save_drive(enabled):
    save_preference(language_path().with_name("drive"), "1" if enabled else "0")


def save_preference(path, choice):
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    file = tempfile.NamedTemporaryFile(dir=path.parent, delete=False)
    try:
        with file:
            file.write((choice + "\n").encode("ascii"))
        os.replace(file.name, path)
    finally:
        Path(file.name).unlink(missing_ok=True)


CHOICE = load_choice()
LANGUAGE = system_language() if CHOICE == "system" else CHOICE


def tr(text, **values):
    translated = RU[text] if LANGUAGE == "ru" else text
    return translated.format(**values) if values else translated


def size_text(n):
    # Keep units in the selected UI language even on minimal Linux installs
    # without locale data. The transfer counters use decimal units.
    units = ("Б", "кБ", "МБ", "ГБ", "ТБ") if LANGUAGE == "ru" else ("B", "kB", "MB", "GB", "TB")
    scale = 0
    while n >= 1000 and scale + 1 < len(units):
        n /= 1000
        scale += 1
    value = f"{n:.1f}" if scale else str(n)
    if LANGUAGE == "ru":
        value = value.replace(".", ",")
    return value + " " + units[scale]


RU = {
    "MCP stopped, but the temporary key may remain on disk.": "MCP остановлен, но временный ключ мог остаться на диске.",
    "Enable…": "Включить…",
    "Enable": "Включить",
    "Disable": "Отключить",
    "Copy JSON": "Копировать JSON",
    "On for this session. Install tailshare-mcp alongside TailShare or update the full path in the JSON. Keep the configuration private.":
        "До конца сеанса. Установите tailshare-mcp отдельно рядом с TailShare или измените полный путь к программе в JSON. Не публикуйте конфигурацию.",
    "MCP access": "Доступ через MCP",
    "Allow MCP access?": "Разрешить доступ через MCP?",
    "MCP setup failed. Try again.": "Ошибка настройки MCP. Повторите попытку.",
    "Transfer and queue counts": "Счётчики передач и очереди",
    "Allow diagnostics and optional transfer controls. Requires the separate tailshare-mcp program.":
        "Диагностика и управление передачами по выбору. Требуется отдельный компонент tailshare-mcp.",
    "Any app with the temporary key can read transfer and queue counts until you disable MCP or end this session. Optional permissions allow reading the listed details immediately. Each action needs your approval.":
        "До отключения MCP или конца сеанса любая программа с временным ключом сможет читать счётчики передач и очереди. При выборе прав ниже перечисленные данные станут доступны сразу. Каждое действие требует вашего подтверждения.",
    "List paired device names and IDs. Request sending text, links or a file you choose.":
        "Просматривать имена и ID сопряжённых устройств. Запрашивать отправку текста, ссылок или выбранного вами файла.",
    "Read pending offer details. Request accepting or declining an offer.":
        "Просматривать сведения о входящих предложениях. Запрашивать их приём или отклонение.",
    "Read transfer details. Request pausing, resuming or cancelling a transfer.":
        "Просматривать сведения о передачах. Запрашивать паузу, возобновление или отмену.",
    "Send text via MCP?": "Отправить текст через MCP?",
    "Send a link via MCP?": "Отправить ссылку через MCP?",
    "Choose a file to send via MCP?": "Отправить файл через MCP?",
    "Choose file…": "Выбрать файл…",
    "Accept an offer via MCP?": "Принять через MCP?",
    "Decline an offer via MCP?": "Отклонить через MCP?",
    "Pause a transfer via MCP?": "Пауза передачи через MCP?",
    "Resume a transfer via MCP?": "Продолжить через MCP?",
    "Cancel a transfer via MCP?": "Отменить передачу через MCP?",
    "Deny request": "Отказать в доступе",
    "One-time guest download QR code": "QR-код для разового скачивания",
    "Tools": "Инструменты",
    "Tool": "Инструмент",
    "Receiving will pause. Finish transfers, resolve requests and stop Drive activity first.":
        "Приём временно остановится. Сначала завершите передачи, ответьте на запросы и остановите работу Drive.",
    "Run": "Запустить",
    "Stop": "Остановить",
    " (optional)": " (необязательно)",
    "Choose…": "Выбрать…",
    "Private IPv4 address": "Частный адрес IPv4",
    "Check {field}": "Проверьте поле «{field}»",
    "Starting…": "Запуск…",
    "Stopping…": "Остановка…",
    "Running…": "Выполняется…",
    "Failed": "Ошибка",
    "Finished": "Завершено",
    "QUIC transport": "Передача по QUIC",
    "Requires Tailscale.": "Требуется Tailscale.",
    "Calculate SHA-256 before sending": "Вычислять SHA-256 до отправки",
    "Reads the entire file before starting the transfer.": "Файл будет полностью прочитан до начала передачи.",
    "Remove this offline copy?": "Удалить эту локальную копию?",
    "The original on the other device will stay intact.": "Оригинал на другом устройстве сохранится.",
    "Remove copy": "Удалить копию",
    "Invalid image preview": "Не удалось показать миниатюру",
    "Image preview": "Просмотр изображения",
    "Image preview · PNG or JPEG up to 16 MiB and 16 MP": "Миниатюра · PNG или JPEG до 16 МиБ и 16 Мп",
    "Offline copy removed": "Локальная копия удалена",
    "Disconnect": "Отключить",
    "Show secret address": "Показать секретный адрес",
    "Hide secret address": "Скрыть секретный адрес",
    "Connect WebDAV…": "Подключить WebDAV…",
    "Connect WebDAV for one hour?": "Подключить WebDAV на час?",
    "Read files from {peer} in Files. Read files may remain on this computer. Anyone with the secret address on this computer can access the folder. Keep the address private.": "Папка устройства {peer} будет доступна в «Файлах». Прочитанные файлы могут остаться на компьютере. Секретный адрес даёт доступ к папке любому пользователю этого компьютера. Не передавайте его другим.",
    "WebDAV disconnected": "WebDAV отключён",
    "Cannot verify WebDAV connection": "Не удалось проверить подключение WebDAV",
    "In Files, press Ctrl+L and enter the secret address.": "В «Файлах» нажмите Ctrl+L и введите секретный адрес.",
    "Drive memory cache, MiB": "Кеш Drive в памяти, МиБ",
    "Drive disk cache, MiB": "Кеш Drive на диске, МиБ",
    "0 disables caching. Pinning requires a disk cache.": "0 отключает кеш. Для закрепления нужен дисковый кеш.",
    "Read-only for one hour": "Чтение на один час",
    "Clear Drive cache?": "Очистить кеш Drive?",
    "This also deletes pinned copies on this computer.": "Будут удалены и закреплённые копии на этом компьютере.",
    "Clear": "Очистить",
    "Show Drive": "Показывать Drive",
    "Browse paired devices. Sharing a folder requires confirmation.": "Просмотр файлов сопряжённых устройств. Для доступа к папке нужно подтверждение.",
    "Prefetch Drive blocks": "Читать блоки Drive заранее",
    "Browse files": "Открыть список",
    "Share folder…": "Дать доступ…",
    "Pinned files": "Закреплённые",
    "Search by name or path": "Поиск по имени или пути",
    "Previous page": "Предыдущая страница",
    "Next page": "Следующая страница",
    "Allow reading for one hour?": "Разрешить чтение на час?",
    "{peer} can read and copy all files, including hidden files, in this folder and every subfolder. Stop sharing earlier in Drive.": "Устройство {peer} сможет читать и копировать все файлы, включая скрытые, в этой папке и всех вложенных папках. Доступ можно закрыть раньше во вкладке Drive.",
    "Share": "Открыть доступ",
    "No files": "Нет файлов",
    "Sharing stopped": "Доступ закрыт",
    "Drive operation failed · {reason}": "Ошибка Drive · {reason}",
    "Stop sharing": "Закрыть доступ",
    "Clear cache…": "Очистить кеш…",
    "Could not save the Drive preference": "Не удалось сохранить настройку Drive",
    "Device changed. Refresh the list.": "Устройство изменилось. Обновите список.",
    "Saving…": "Сохраняем…",
    "Working…": "Выполняется…",
    "Choose a local folder below the filesystem root": "Выберите локальную папку ниже корня файловой системы",
    "Choose a new local file": "Укажите новый локальный файл",
    "Operation cancelled": "Операция отменена",
    "No paired devices": "Нет сопряжённых устройств",
    "Pin offline": "Закрепить для доступа без сети",
    "Enable disk caching in Network": "Включите кеш на диске в разделе «Сеть»",
    "Text preview": "Просмотр текста",
    "Close": "Закрыть",
    "Saved · {path}": "Сохранено · {path}",
    "Available offline": "Доступно без сети",
    "Cache cleared": "Кеш очищен",
    "File bundle": "Набор файлов",
    "File": "Файл",
    "Image": "Изображение",
    "Link": "Ссылка",
    "Text": "Текст",
    "Contacts": "Контакты",
    "Calendar": "Календарь",
    "Audio": "Аудио",
    "Video": "Видео",
    "Location": "Геоданные",
    "Note": "Заметка",
    "Transfer": "Передача",
    "File bundle · 1 item": "Набор файлов · 1 шт.",
    "File bundle · {count} items": "Набор файлов · {count} шт.",
    "Preparing SHA-256 and waiting for approval": "Подготовка SHA-256 и ожидание подтверждения",
    "Preparing or waiting for approval": "Подготовка или ожидание подтверждения",
    "Waiting for approval": "Ожидание подтверждения",
    "Receiving…": "Приём…",
    "Waiting for delivery confirmation…": "Ожидание подтверждения доставки…",
    "Verifying and saving…": "Проверка и сохранение…",
    "{done} of {total}": "{done} из {total}",
    " · Waiting for data…": " · Ожидание данных…",
    "/s": "/с",
    " · remaining ": " · осталось ",
    "Pause": "Пауза",
    "Resume": "Продолжить",
    "Resume sending": "Продолжить отправку",
    "Remote deletion requires a connection and Partial v2.": "Для удаления на другом устройстве нужны связь и Partial v2.",
    "Partial downloads": "Незавершённые загрузки",
    "Delete": "Удалить",
    "Dismiss": "Убрать",
    "Delete partial download?": "Удалить загруженную часть?",
    "Send again?": "Повторить отправку?",
    "Send the same selection again to resume.": "Для докачки повторите отправку тех же файлов.",
    "Cancel transfer": "Отменить передачу",
    "Cancel transfer · ": "Отменить передачу · ",
    "Refresh devices and networks (Ctrl+R)": "Обновить устройства и сети (Ctrl+R)",
    "Network": "Сеть",
    "Inbox": "Входящие",
    "No transfers yet": "Пока нет передач",
    "Requests from trusted devices will appear here.": "Здесь появятся запросы от доверенных устройств.",
    "Could not start the local TailShare service": "Не удалось запустить локальный модуль TailShare",
    "Recipient": "Получатель",
    "Device": "Устройство",
    "Pairing": "Сопряжение",
    "Check device and trust settings": "Проверить устройство и доверие",
    "From Files": "Из «Файлов»",
    "Clear selection": "Сбросить выбор",
    "Review…": "Проверить…",
    "Files": "Файлы",
    "Files and photos": "Файлы и фотографии",
    "One approval for all items": "Одно подтверждение",
    "Folder": "Папка",
    "Entire folder without compression": "Целиком, без архива",
    "Choose": "Выбрать",
    "Clipboard image": "Изображение из буфера",
    "Preview and send as PNG": "Проверить и отправить в PNG",
    "Preview": "Посмотреть",
    "Message": "Сообщение",
    "Paste from clipboard": "Вставить из буфера",
    "Write a message": "Напишите сообщение",
    "Send with attachments": "Отправить вместе с вложениями",
    "Send": "Отправить",
    "With files…": "С файлами…",
    "With a folder…": "С папкой…",
    "Outgoing transfers": "Исходящие передачи",
    "Cancel all": "Отменить все",
    "Trust": "Доверие",
    "This device": "Это устройство",
    "Pairing QR code": "QR-код для сопряжения",
    "Device ID": "Идентификатор",
    "Copy fingerprint": "Скопировать отпечаток",
    "Other device": "Другое устройство",
    "Compare the fingerprints on both screens. Both devices must trust each other.": "Сверьте отпечатки на обоих экранах. Для обмена добавьте доверие с обеих сторон.",
    "QR code": "QR-код",
    "Open an image to verify": "Открыть изображение для проверки",
    "Open a QR code image": "Открыть изображение QR-кода",
    "Device ID or lan:IPv4": "ID устройства или lan:IPv4",
    "SHA-256 fingerprint or TailShare code": "Отпечаток SHA-256 или код TailShare",
    "Review and add…": "Проверить и добавить…",
    "Revoke trust…": "Отозвать доверие…",
    "Connection": "Подключение",
    "Use the installed service": "Через установленную службу",
    "Connect": "Подключить",
    "Connected": "Подключено",
    "Local network": "Локальная сеть",
    "Choose a private IPv4 address. Devices on the subnet can discover your name and LAN fingerprint. Uses TCP 28116 and UDP 28117.": "Выберите частный IPv4-адрес. Устройства в подсети смогут узнать имя и отпечаток LAN. Используются TCP 28116 и UDP 28117.",
    "Profile limits": "Лимиты профиля",
    "Applies to all outgoing files combined. Set to 0 for unlimited speed.": "На все исходящие файлы вместе. 0 снимает ограничение скорости.",
    "Inbox, MiB": "Входящие, МиБ",
    "Streams (0 = automatic)": "Потоки (0 = авто)",
    "Block compression (enable on both devices)": "Сжатие блоков (включите на обоих устройствах)",
    "Low power mode": "Режим энергосбережения",
    "Use up to two streams and disable compression.": "До двух потоков без сжатия.",
    "Upload, KiB/s": "Отправка, КиБ/с",
    "Apply…": "Применить…",
    "Keep the app open while receiving.": "Во время приёма оставьте приложение открытым.",
    "At least 64 KiB/s or 0 for unlimited speed": "Минимум 64 КиБ/с или 0 без ограничения",
    "Auto": "Авто",
    "Auto prefers LAN and keeps Tailscale. This subnet will see your device name and profile fingerprint. Active transfers will stop.": "Авто предпочитает LAN и сохраняет Tailscale. В этой подсети будут видны имя устройства и отпечаток профиля. Текущие передачи прервутся.",
    "Not connected": "Нет подключения",
    "Connected · ": "Подключено · ",
    "Minimum speed is 64 KiB/s": "Минимальная скорость — 64 КиБ/с",
    "Change limits?": "Изменить лимиты?",
    "Applying these settings reconnects TailShare. Active transfers will stop, and your draft and session history will be cleared.": "Для применения потребуется переподключение. Текущие передачи прервутся, черновик и история сеанса будут очищены.",
    "Apply": "Применить",
    "Could not queue the command. Check the data size and connection.": "Не удалось поставить команду в очередь. Проверьте размер данных и подключение.",
    "Disconnected": "Нет соединения",
    "Connecting…": "Подключение…",
    "Switch networks?": "Сменить сеть?",
    "Active transfers will stop. Each network has its own trust settings.": "Текущие передачи прервутся. У каждой сети свои настройки доверия.",
    "Switch": "Переключить",
    "Cancel": "Отмена",
    " · Pairing required": " · Требуется сопряжение",
    " · Offline": " · Не в сети",
    "Choose a recipient": "Выберите получателя",
    "No devices found": "Устройства не найдены",
    "Trusted device": "Доверенное устройство",
    "Choose Tailscale or a local network.": "Выберите Tailscale или локальную сеть.",
    "Choose network": "Выбрать сеть",
    "Select a device from the list above.": "Укажите устройство в списке выше.",
    "Pair your devices": "Сопрягите устройства",
    "Add a device": "Добавьте устройство",
    "Compare the fingerprints on both devices before your first transfer.": "Сверьте отпечатки на обоих устройствах для первого обмена.",
    "Go to pairing": "Перейти к сопряжению",
    "Check the ID and the full SHA-256 fingerprint": "Проверьте ID и полный отпечаток SHA-256",
    "Trust this device?": "Доверять устройству?",
    "{peer}\n\nCompare every group of letters and digits with the other screen.\n\n{fingerprint}": "{peer}\n\nСверьте все группы цифр и букв на втором экране.\n\n{fingerprint}",
    "Trust device": "Доверять",
    "Revoke trust?": "Отозвать доверие?",
    "Revoke": "Отозвать",
    "Copied": "Скопировано",
    "Use text up to 64 KiB": "Нужен текст размером до 64 КиБ",
    "No text on the clipboard": "В буфере нет текста",
    "Choose an image up to 32 megapixels": "Нужно изображение до 32 мегапикселей",
    "Send this image?": "Отправить изображение?",
    "Wait for the previous images to finish processing": "Дождитесь обработки предыдущих изображений",
    "Could not prepare a PNG of up to 64 MiB": "Не удалось подготовить PNG размером до 64 МиБ",
    "Could not verify the link": "Не удалось проверить ссылку",
    "Open with": "Открыть в",
    "System default": "Как в системе",
    "Remember this choice for {scheme} in TailShare": "Запомнить для {scheme} в TailShare",
    "Open this link?": "Открыть ссылку?",
    "Open": "Открыть",
    "No suitable app found or the app failed to launch": "Нет подходящего приложения или запуск не удался",
    "Could not save your choice": "Не удалось сохранить выбор",
    "Paste a link": "Вставьте ссылку",
    "Enter a supported link up to 16 KiB, such as https://example.org.": "Укажите ссылку с поддерживаемой схемой, например https://example.org, до 16 КиБ.",
    "Maximum text size is 64 KiB.": "Максимальный размер текста — 64 КиБ.",
    "Enter an HTTP(S), tg, discord, spotify, zoommtg or steam link up to 16 KiB": "Нужна ссылка HTTP(S), tg, discord, spotify, zoommtg или steam до 16 КиБ",
    "Maximum text size is 64 KiB, with no null characters": "Максимальный размер текста — 64 КиБ, без нулевых символов",
    "Choose up to 4,096 local files with paths totaling up to 500 KiB": "Выберите до 4096 локальных файлов с путями до 500 КиБ в сумме",
    "Choose paths encoded in UTF-8": "Выберите пути в кодировке UTF-8",
    "Could not select the local file": "Не удалось выбрать локальный файл",
    "Send or clear the previous selection first": "Сначала отправьте или сбросьте предыдущий выбор",
    "Choose up to 4,096 local files or folders without control characters": "Выберите до 4096 локальных файлов или папок без служебных символов",
    "Items selected — {count} · {name}": "{count} шт. · {name}",
    "Choose a trusted device under Recipient": "Выберите доверенное устройство в разделе «Получатель»",
    "Check file availability. Symbolic links and special files are not allowed.": "Проверьте доступность файлов. Символические ссылки и специальные файлы запрещены.",
    "Recipient — {peer}\nFiles — {files} · folders — {folders}": "Получатель — {peer}\nФайлов — {files} · папок — {folders}",
    "\nFolders will be sent with all their contents.": "\nПапки отправятся со всем содержимым.",
    "Folder · ": "Папка · ",
    "Recipient or selection changed. Review again.": "Получатель или выбор изменился. Проверьте ещё раз.",
    "Files changed. Review the selection again.": "Файлы изменились. Проверьте выбор ещё раз.",
    "Send selection?": "Отправить выбор?",
    "And {count} more": "И ещё {count}",
    "Shorten the message or choose fewer files. A bundle can hold up to 4,096 items.": "Сократите сообщение или выберите меньше файлов. Пакет вмещает до 4096 элементов.",
    "The name {name} is already in use. Rename the attachment.": "Имя {name} занято. Переименуйте вложение.",
    "link": "ссылку",
    "text": "текст",
    "the entire folder": "всю папку",
    "files": "файлы",
    "Send {content} and {attachment}?": "Отправить {content} и {attachment}?",
    "Send together": "Отправить вместе",
    "Send the entire folder?": "Отправить папку целиком?",
    "Send files?": "Отправить файлы?",
    "Decline": "Отклонить",
    "Accept": "Принять",
    "Open…": "Открыть…",
    "Copy": "Копировать",
    "New folder…": "В новую папку…",
    "Save a copy…": "Сохранить копию…",
    "Enable LAN": "Включить LAN",
    "Waiting for recipient": "Ожидание получателя",
    "The local service has stopped": "Локальная служба завершила работу",
    "New transfer request": "Новый запрос на передачу",
    "Could not finish receiving": "Не удалось завершить приём",
    "Choose local files instead of URIs": "Выберите локальные файлы вместо URI",
    "Absolute paths are required": "Требуются абсолютные пути",
    "Move the app to a folder without special characters": "Переместите приложение в каталог без служебных символов",
    "Invalid symbolic link in the path — {path}": "Недопустимая ссылка в пути — {path}",
    "Invalid file — {path}": "Недопустимый файл — {path}",
    "Keep tailshare.py and the tailshare executable in the same folder": "Нужны соседние файлы tailshare.py и исполняемый tailshare",
    "Unrecognized or damaged installation record — {path}": "Чужая или повреждённая запись установки — {path}",
    "File does not belong to this installation and was left untouched — {path}": "Файл не принадлежит этой установке, оставлен без изменений — {path}",
    "Done": "Готово",
    "Could not connect to Tailscale. Check that the local service is running.":
        "Нет связи с Tailscale. Проверьте, запущена ли локальная служба.",
    "Language": "Язык",
    "System": "Как в системе",
    "Language changes apply next time you open TailShare.": "Язык изменится при следующем запуске TailShare.",
    "Could not save the language preference": "Не удалось сохранить язык",
    "Set up or remove TailShare in GNOME Files.": "Добавить или удалить TailShare в «Файлах» GNOME.",
    "Usage": "Использование",
    "File operation failed": "Не удалось выполнить операцию с файлом",
    "Invalid installation record": "Повреждённая запись установки",
}


# The helper protocol keeps the original message for older clients. Translate
# only status/error fields, never peer names, clipboard contents or file paths.
LEGACY = {
    "Отправка…": "Sending…",
    "Доставлено": "Delivered",
    "Файл сохранён": "File saved",
    "Соединение закрыто": "Connection closed",
    "Подключитесь к сети": "Connect to a network",
    "Уже сохраняются два файла": "Two files are already being saved",
    "Файл отсутствует в истории": "File not found in history",
    "Очередь заполнена": "Queue full",
    "Неизвестная команда": "Unknown command",
    "Отменено до начала отправки": "Cancelled before sending",
    "адрес недоступен в выбранной локальной сети": "Address not available on the selected network",
    "выберите от 1 до 4096 объектов": "Choose between 1 and 4,096 items",
    "Квота от 1 МиБ до 8 ТиБ, скорость от 64 КиБ/с до 1 ТиБ/с или 0 без ограничения":
        "Use an inbox limit from 1 MiB to 8 TiB and a speed from 64 KiB/s to 1 TiB/s, or 0 for unlimited speed",
}

ERRORS = {
    "invalid arguments": "Неверные параметры",
    "Tailscale is not connected": "Tailscale не подключён",
    "unknown tailnet": "Неизвестная сеть Tailscale",
    "no usable Tailscale address": "Нет подходящего адреса Tailscale",
    "Tailscale profile or address changed, restart TailShare":
        "Профиль или адрес Tailscale изменился. Перезапустите TailShare",
    "unknown or expired Tailscale peer": "Устройство Tailscale неизвестно или срок его действия истёк",
    "Tailscale peer address changed": "Адрес устройства Tailscale изменился",
    "unverified Tailscale peer": "Устройство Tailscale не проверено",
    "Tailscale peer address mismatch": "Адрес устройства Tailscale не совпадает",
    "select an assigned private IPv4 LAN address": "Выберите локальный IPv4-адрес этого устройства",
    "unsafe, duplicate or excessive batch entries": "Небезопасные, повторяющиеся или лишние элементы в наборе",
    "folder changed": "Папка изменилась",
    "special file or link in selected folder": "В папке есть специальный файл или ссылка",
    "invalid or missing entry": "Элемент недоступен или повреждён",
    "folder contents changed": "Содержимое папки изменилось",
    "missing batch": "Набор файлов не найден",
    "batch changed": "Набор файлов изменился",
    "destination inside source": "Укажите расположение за пределами исходной папки",
    "queue full": "Очередь заполнена",
    "queue capacity is 32": "В очереди может быть до 32 передач",
    "invalid or changed file": "Файл повреждён или изменился",
    "source changed, select it again": "Исходный файл изменился. Выберите его заново",
    "expected a regular file, not a symlink or directory": "Выберите обычный файл",
    "unsupported transfer": "Тип передачи не поддерживается",
    "no matching item among the last 16 received": "Среди последних 16 получений нет такого элемента",
    "invalid inbox directory": "Недопустимая папка входящих",
    "listener stopped": "Приём остановлен",
    "missing private config directory": "Отсутствует личная папка настроек",
    "profile directory is not private": "Закройте доступ других пользователей к папке профиля",
    "inbox directory must be private": "Папка входящих должна быть доступна только вам",
    "no active operation": "Активных операций нет",
    "peer has no pin": "Нет отпечатка устройства",
    "invalid LAN peer or local fingerprint": "Неверное устройство LAN или локальный отпечаток",
    "that is your own fingerprint": "Это ваш собственный отпечаток",
    "invalid TailShare pairing code": "Неверный код сопряжения TailShare",
    "expected PNG up to 32 megapixels": "Выберите PNG до 32 мегапикселей",
    "clipboard PNG exceeds 64 MiB": "PNG в буфере занимает больше 64 МиБ",
    "invalid folder": "Недопустимая папка",
    "choose a regular folder with a portable name": "Выберите обычную папку с переносимым именем",
    "empty folder": "Папка пуста",
    "invalid trust store": "Повреждено хранилище доверенных устройств",
    "invalid trust entry": "Повреждена запись о доверенном устройстве",
    "expected peer ID and full SHA-256 fingerprint": "Укажите ID устройства и полный отпечаток SHA-256",
    "pin conflict, unpin first": "Отпечаток не совпадает. Сначала отзовите прежнее доверие",
    "fingerprint already belongs to another peer": "Этот отпечаток уже принадлежит другому устройству",
    "tailshare closed": "TailShare закрыт",
    "untrusted peer": "Устройство не является доверенным",
    "unknown or inactive offer": "Запрос неизвестен или уже недействителен",
    "invalid link": "Некорректная ссылка",
    "rejected": "Передача отклонена",
    "expired": "Время ожидания истекло",
    "busy": "Устройство занято",
    "unexpected protocol response": "Неожиданный ответ устройства",
    "context deadline exceeded": "Время ожидания истекло",
    "context canceled": "Операция отменена",
}


def service_message(event):
    raw = event["message"]
    if raw.startswith("Failed to connect to local Tailscale daemon for "):
        return tr("Could not connect to Tailscale. Check that the local service is running.")
    if LANGUAGE == "en":
        return event.get("messageEn") or LEGACY.get(raw, raw)
    return ERRORS.get(raw, raw)
