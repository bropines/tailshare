//! One locale per process, shared by the GUI and notification-area threads.
//! Protocol values, paths and message payloads are never translated.
use crate::material;
use std::sync::atomic::{AtomicBool, Ordering};

static RUSSIAN: AtomicBool = AtomicBool::new(false);

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[repr(u32)]
pub enum Language {
    System,
    English,
    Russian,
}

impl Language {
    fn decode(value: u32) -> Self {
        match value {
            1 => Self::English,
            2 => Self::Russian,
            _ => Self::System,
        }
    }

    pub fn load() -> Self {
        Self::decode(material::read_language())
    }

    fn is_russian(self, system: u16) -> bool {
        match self {
            Self::System => system & 0x03ff == 0x19, // PRIMARYLANGID / LANG_RUSSIAN
            Self::English => false,
            Self::Russian => true,
        }
    }

    pub fn activate(self) {
        #[cfg(windows)]
        let system = unsafe { windows_sys::Win32::Globalization::GetUserDefaultUILanguage() };
        #[cfg(not(windows))]
        let system = 0;
        RUSSIAN.store(self.is_russian(system), Ordering::Release);
    }

    pub fn commit(self) -> bool {
        self.activate();
        material::save_language(self as u32)
    }
}

pub fn russian() -> bool {
    RUSSIAN.load(Ordering::Acquire)
}

pub fn tr<'a>(ru: &'a str, en: &'a str) -> &'a str {
    if russian() {
        ru
    } else {
        en
    }
}

macro_rules! local_format {
    ($ru:literal, $en:literal $(, $arg:expr)* $(,)?) => {
        if $crate::locale::russian() {
            format!($ru $(,$arg)*)
        } else {
            format!($en $(,$arg)*)
        }
    };
}
pub(crate) use local_format;

// Keep both forms of persistent status messages so changing the language
// does not clear an actionable error or restart a transfer.
#[derive(Clone, Debug)]
pub struct Status {
    pub ru: String,
    pub en: String,
}
impl Status {
    pub fn new(ru: impl Into<String>, en: impl Into<String>) -> Self {
        Self {
            ru: ru.into(),
            en: en.into(),
        }
    }
    pub fn event(event: &serde_json::Value) -> Self {
        let raw = crate::s(event, "message");
        let text = |key| event[key].as_str().filter(|v| !v.is_empty());
        Self::new(
            text("messageRu").unwrap_or_else(|| russian_error(raw)),
            text("messageEn").unwrap_or(match raw {
                "expired" => "Transfer request is no longer active",
                _ => raw,
            }),
        )
    }
    pub fn text(&self) -> &str {
        tr(&self.ru, &self.en)
    }
}

fn russian_error(message: &str) -> &str {
    match message {
        "tailshare closed" => "Сеанс TailShare закрыт",
        "untrusted peer" => "Устройство не входит в список доверенных",
        "unknown or inactive offer" => "Запрос передачи больше не активен",
        "invalid link" => "Некорректная ссылка",
        "rejected" => "Получатель отклонил запрос",
        "expired" => "Запрос передачи больше не активен",
        "busy" => "Получатель занят",
        "unexpected protocol response" => "Неожиданный ответ устройства",
        "invalid or changed file" => "Файл недоступен или изменился",
        "context deadline exceeded" => "Время ожидания истекло",
        "context canceled" => "Операция отменена",
        "Tailscale is not connected" => "Нет подключения к Tailscale",
        "unknown tailnet" => "Неизвестная сеть Tailscale",
        "no usable Tailscale address" => "Нет доступного адреса Tailscale",
        "Tailscale profile or address changed, restart TailShare" => {
            "Профиль или адрес Tailscale изменился. Перезапустите TailShare"
        }
        "unknown or expired Tailscale peer" => {
            "Устройство неизвестно или его ключ Tailscale устарел"
        }
        "Tailscale peer address changed" => "Адрес устройства в Tailscale изменился",
        "unverified Tailscale peer" => "Устройство Tailscale не прошло проверку",
        "Tailscale peer address mismatch" => "Адрес устройства в Tailscale не совпадает",
        "invalid TailShare pairing code" => "Неверный код сопряжения TailShare",
        "invalid trust store" => "Повреждён список доверенных устройств",
        "invalid trust entry" => "Повреждена запись о доверенном устройстве",
        "expected peer ID and full SHA-256 fingerprint" => {
            "Укажите ID устройства и полный отпечаток SHA-256"
        }
        "pin conflict, unpin first" => "Отпечаток изменился. Сначала отмените сопряжение",
        "fingerprint already belongs to another peer" => {
            "Этот отпечаток уже принадлежит другому устройству"
        }
        "Windows text clipboard unavailable" => {
            "Не удалось прочитать текст из буфера обмена Windows"
        }
        "expected PNG up to 32 megapixels" => "Нужно изображение PNG до 32 Мп",
        "clipboard PNG exceeds 64 MiB" => "Изображение в буфере обмена больше 64 МиБ",
        "invalid or oversized clipboard" => {
            "В буфере обмена слишком много данных или неподдерживаемый формат"
        }
        "unsafe, duplicate or excessive folder entries"
        | "unsafe, duplicate or excessive batch entries" => {
            "В наборе слишком много объектов, небезопасные пути или дубликаты"
        }
        "folder changed" | "folder contents changed" => "Содержимое папки изменилось",
        "cannot archive temporary storage into itself" => {
            "Нельзя упаковать временную папку в неё же"
        }
        "invalid folder" => "Некорректная папка",
        "ZIP exceeds 2 GiB" => "Архив ZIP больше 2 ГиБ",
        "empty folder" => "Папка пуста",
        "special file, link or folder over 2 GiB" => {
            "В папке есть специальный файл, ссылка или превышен лимит 2 ГиБ"
        }
        "choose a regular folder with a portable name" => {
            "Выберите обычную папку с именем, допустимым на всех платформах"
        }
        "invalid inbox directory" => "Неверная папка для входящих файлов",
        "listener stopped" => "Приём подключений остановлен",
        "source changed, select it again" => "Исходный файл изменился. Выберите его заново",
        "invalid quoted path" => "Неверный путь в кавычках",
        "no matching item among the last 16 received" => {
            "Среди последних 16 входящих нет такого объекта"
        }
        "unsupported transfer" => "Этот тип передачи не поддерживается",
        "queue capacity is 32" => "В очереди может быть до 32 передач",
        "expected nonempty UTF-8 text up to 64 KiB, without NUL" => {
            "Введите непустой текст UTF-8 до 64 КиБ без символа NUL"
        }
        "empty path" => "Путь не указан",
        "expected a regular file, not a symlink or directory" => {
            "Выберите обычный файл без символических ссылок"
        }
        "inbox directory must be private" => {
            "Ограничьте доступ к папке входящих своей учётной записью"
        }
        "invalid LAN peer or local fingerprint" => {
            "Некорректное устройство в локальной сети или собственный отпечаток"
        }
        "peer has no pin" => "Устройство ещё не сопряжено",
        "missing private config directory" => "Не найдена личная папка настроек",
        "no active operation" => "Нет активных операций",
        "that is your own fingerprint" => "Это отпечаток вашего устройства",
        "profile directory is not private" => "Папка профиля доступна другим пользователям",
        "no matching failed file" => "Нет такой неудачной передачи файла",
        "queue full" => "Очередь заполнена",
        "destination inside source" => "Папка назначения находится внутри исходной папки",
        "special file or link in selected folder" => {
            "Выбранная папка содержит специальный файл или ссылку"
        }
        "batch changed" => "Набор файлов изменился",
        "invalid or missing entry" => "Некорректная или отсутствующая запись",
        "missing batch" => "Набор файлов не найден",
        _ => message,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn language_selection_and_storage() {
        for (setting, russian, other) in [
            (0, true, false),
            (1, false, false),
            (2, true, true),
            (99, true, false),
        ] {
            let l = Language::decode(setting);
            assert_eq!(l.is_russian(0x0419), russian);
            assert_eq!(l.is_russian(0x0819), russian);
            assert_eq!(l.is_russian(0x0409), other);
            assert_eq!(l.is_russian(0x0422), other);
            assert_eq!(l.is_russian(0), other);
            assert_eq!(Language::decode(l as u32), l);
        }
    }
    #[test]
    fn receiver_pause_is_not_a_timeout() {
        let inactive = Status::event(&serde_json::json!({"message":"expired"}));
        let timeout = Status::event(&serde_json::json!({"message":"context deadline exceeded"}));
        assert_ne!(inactive.ru, timeout.ru);
        assert!(inactive.en.contains("no longer active"));
    }
    #[test]
    fn status_keeps_both_messages_and_protocol_data() {
        let event = serde_json::json!({"message":"untrusted peer","messageEn":"Pair this device first","value":"untrusted peer"});
        let status = Status::event(&event);
        assert!(status.ru.contains("доверенных"));
        assert_eq!(status.en, "Pair this device first");
        assert_eq!(event["value"], "untrusted peer");
        let old = Status::event(&serde_json::json!({"message":"OS error 42"}));
        assert_eq!(old.ru, old.en);
    }
}
