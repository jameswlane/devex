//go:build !windows

package system

import (
	"context"
	"fmt"
	"net"
)

// checkPortAvailable reports an error when a TCP port is in use.
func checkPortAvailable(ctx context.Context, port int) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return err
	}
	return listener.Close()
}
