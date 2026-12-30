package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
)

func usbInterfaces(ctx context.Context, interfaces []net.Interface) (map[int]bool, error) {
	usb := map[int]bool{}
	for _, iface := range interfaces {
		target, err := os.Readlink(filepath.Join("/sys/class/net", iface.Name, "device/subsystem"))
		if err == nil && filepath.Base(target) == "usb" {
			usb[iface.Index] = true
		}
	}
	return usb, ctx.Err()
}
