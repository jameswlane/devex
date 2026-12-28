//go:build !windows

package system

import (
	"context"
	"errors"
	"net"
	"strconv"
	"syscall"
)

// checkPortAvailable reports an error when a TCP port is in use. macOS lets a
// process listen on every interface while another holds the port on loopback, so
// loopback is checked separately. There only "in use" counts: a host can lack
// IPv6 or refuse a low port on one address.
func checkPortAvailable(ctx context.Context, port int) error {
	if err := listenOnce(ctx, "", port); err != nil {
		return err
	}
	for _, loopback := range []string{"127.0.0.1", "::1"} {
		if err := listenOnce(ctx, loopback, port); errors.Is(err, syscall.EADDRINUSE) {
			return err
		}
	}
	return nil
}

func listenOnce(ctx context.Context, host string, port int) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return listener.Close()
}
