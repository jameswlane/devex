//go:build windows

package system

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// soExclusiveAddrUse is SO_EXCLUSIVEADDRUSE, defined by Winsock as
// ~SO_REUSEADDR. It makes bind fail when any local address uses the port.
const soExclusiveAddrUse = ^windows.SO_REUSEADDR

// checkPortAvailable reports an error when a TCP port is in use. It binds the
// port but never listens: listening on every interface makes Windows Firewall
// ask the user to allow devex through, for a check that accepts no connections.
func checkPortAvailable(_ context.Context, port int) error {
	if port < 0 || port > 65535 {
		return fmt.Errorf("invalid port %d", port)
	}
	var data windows.WSAData
	if err := windows.WSAStartup(0x202, &data); err != nil {
		return fmt.Errorf("start Winsock: %w", err)
	}
	defer func() { _ = windows.WSACleanup() }()

	if err := bindPort(windows.AF_INET, &windows.SockaddrInet4{Port: port}); err != nil {
		return err
	}
	err := bindPort(windows.AF_INET6, &windows.SockaddrInet6{Port: port})
	// A host without IPv6 has nothing on its IPv6 ports.
	if errors.Is(err, windows.WSAEAFNOSUPPORT) || errors.Is(err, windows.WSAEADDRNOTAVAIL) {
		return nil
	}
	return err
}

func bindPort(family int, address windows.Sockaddr) error {
	socket, err := windows.Socket(family, windows.SOCK_STREAM, windows.IPPROTO_TCP)
	if err != nil {
		return fmt.Errorf("open socket: %w", err)
	}
	defer func() { _ = windows.Closesocket(socket) }()
	if err := windows.SetsockoptInt(socket, windows.SOL_SOCKET, soExclusiveAddrUse, 1); err != nil {
		return fmt.Errorf("request exclusive port: %w", err)
	}
	if err := windows.Bind(socket, address); err != nil {
		return fmt.Errorf("bind port: %w", err)
	}
	return nil
}
