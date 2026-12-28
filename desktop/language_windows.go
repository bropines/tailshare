package main

import (
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"os"
	"path/filepath"
)

// Match the Rust UI's preference even when the companion cannot start.
func windowsRussian() bool {
	if portablePath != "" || portableErr != nil {
		if portableErr == nil {
			val, _ := os.ReadFile(filepath.Join(portablePath, "Language"))
			if string(val) == "1" || string(val) == "2" {
				return string(val) == "2"
			}
		}
	} else {
		k, err := registry.OpenKey(registry.CURRENT_USER, `Software\TailShare\Appearance`, registry.QUERY_VALUE)
		if err == nil {
			defer k.Close()
			value, kind, err := k.GetIntegerValue("Language")
			if err == nil && kind == registry.DWORD && (value == 1 || value == 2) {
				return value == 2
			}
		}
	}
	lang, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage").Call()
	return lang&0x3ff == 0x19
}

const explorerRU = "Отправить через TailShare…"
const explorerEN = "Send with TailShare…"

func explorerLabel() string {
	if windowsRussian() {
		return explorerRU
	}
	return explorerEN
}
