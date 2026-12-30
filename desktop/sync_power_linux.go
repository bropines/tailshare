package main

import (
	"os"
	"path/filepath"
	"strings"
)

func init() { externalPower = func() bool { return mainsOnline("/sys/class/power_supply") } }
func mainsOnline(root string) bool {
	dirs, _ := os.ReadDir(root)
	for _, d := range dirs {
		read := func(name string) string {
			b, _ := os.ReadFile(filepath.Join(root, d.Name(), name))
			return strings.TrimSpace(string(b))
		}
		switch read("type") {
		case "Mains", "USB", "USB_C", "USB_PD", "Wireless":
			if read("online") == "1" {
				return true
			}
		}
	}
	return false
}
