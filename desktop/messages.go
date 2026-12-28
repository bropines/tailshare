package main

import (
	"fmt"

	"github.com/bropines/tailshare"
)

// Keep message stable for older clients and command correlation. Only translate
// diagnostics we own, never peer names, file names or transferred text.
var englishMessages = map[string]string{
	"Подключитесь к сети":                               "Connect to a network first.",
	"Веб-интерфейс доступен только в режиме Tailscale":  "The web interface requires Tailscale mode.",
	"Не удалось открыть браузер":                        "Could not open the browser.",
	"Отменено до начала отправки":                       "Cancelled before sending.",
	"Уже сохраняются два файла":                         "Two files are already being saved.",
	"Файл отсутствует в истории":                        "This file is no longer in the transfer history.",
	"Очередь заполнена":                                 "The queue is full.",
	"Неизвестная команда":                               "Unknown command.",
	"Отправка…":                                         "Sending…",
	"Соединение закрыто":                                "Connection closed.",
	"Доставлено":                                        "Delivered",
	"Файл сохранён":                                     "File saved",
	"адрес недоступен в выбранной локальной сети":       "This address is unavailable on the selected network.",
	"Введите целые числа в пределах указанных значений": "Enter whole numbers within the specified limits.",
	"выберите от 1 до 4096 объектов":                    "Select between 1 and 4,096 items.",
	fmt.Sprintf("Укажите максимум от 1 до %d потоков или 0 для автоподбора", tailshare.StreamLimit):          fmt.Sprintf("Set the stream limit to 1–%d or use 0 for automatic selection.", tailshare.StreamLimit),
	"Квота от 1 МиБ до 8 ТиБ, скорость от 64 КиБ/с до 1 ТиБ/с или 0 без ограничения":                         "Set a quota of 1 MiB–8 TiB and a rate of 64 KiB/s–1 TiB/s, or 0 for unlimited.",
	"Выберите локальный EXE без ссылок":                                                                      "Choose a local EXE file without symbolic links.",
	"Выберите локальный EXE-файл":                                                                            "Choose a local EXE file.",
	"Нужен PNG или 24/32-битный снимок экрана до 32 Мп":                                                      "Use a PNG or a 24/32-bit screenshot up to 32 megapixels.",
	"Выберите от 1 до 32 локальных файлов или папок без ссылок и сетевых путей":                              "Select 1–32 local files or folders without symbolic links or network paths.",
	"Не удалось передать выбор в окно TailShare. Закройте диалог или завершите предыдущий выбор и повторите": "Close the dialog or finish reviewing the previous selection in TailShare, then try again.",
	"Проверьте формат и размер текста или ссылки":                                                            "Check the format and size of the text or link.",
}

func messageEnglish(s string) string {
	if translated, ok := englishMessages[s]; ok {
		return translated
	}
	return s
}

func localizeMessage(m uiMsg) {
	if message, ok := m["message"].(string); ok {
		m["messageEn"] = messageEnglish(message)
	}
}
