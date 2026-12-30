//go:build !linux && !windows

package main

import (
	"context"
	"errors"
	"net"
)

func usbInterfaces(context.Context, []net.Interface) (map[int]bool, error) {
	return nil, errors.New("USB detection requires Linux or Windows, use lan-addresses and lan instead")
}
