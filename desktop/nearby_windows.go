package main

import (
	"context"
	"golang.org/x/sys/windows"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func usbInterfaces(ctx context.Context, _ []net.Interface) (map[int]bool, error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	const script = `$ErrorActionPreference='Stop'; Get-NetAdapter | Where-Object { $_.PnPDeviceID -like 'USB\*' } | ForEach-Object { $_.ifIndex }`
	cmd := exec.CommandContext(ctx, filepath.Join(sys, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Dir = sys
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	usb := map[int]bool{}
	for _, field := range strings.Fields(string(data)) {
		index, err := strconv.Atoi(field)
		if err != nil {
			return nil, err
		}
		usb[index] = true
	}
	return usb, nil
}
