//go:build !windows

package system

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
)

// checkPortAvailable reports an error when a TCP port is in use. macOS lets a
// process listen on every interface while another holds the port on one address,
// so each local address is checked too. There only "in use" counts: a host can
// refuse a low port on one address, and an address can go away meanwhile.
func checkPortAvailable(ctx context.Context, port int) error {
	if err := listenOnce(ctx, "", port); err != nil {
		return err
	}
	hosts, err := localHosts()
	if err != nil {
		return err
	}
	for _, host := range hosts {
		if err := listenOnce(ctx, host, port); errors.Is(err, syscall.EADDRINUSE) {
			return err
		}
	}
	return nil
}

// localHosts lists the addresses of every network interface. An IPv6 link-local
// address is only valid together with its interface.
func localHosts() ([]string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list network interfaces: %w", err)
	}
	var hosts []string
	for _, iface := range interfaces {
		addresses, err := iface.Addrs()
		if err != nil {
			// A VPN interface, for example, can go away after it was listed.
			if _, gone := net.InterfaceByIndex(iface.Index); gone != nil {
				continue
			}
			return nil, fmt.Errorf("list the addresses of %s: %w", iface.Name, err)
		}
		for _, address := range addresses {
			network, ok := address.(*net.IPNet)
			if !ok {
				continue
			}
			host := net.IPAddr{IP: network.IP}
			if network.IP.To4() == nil && network.IP.IsLinkLocalUnicast() {
				host.Zone = iface.Name
			}
			hosts = append(hosts, host.String())
		}
	}
	return hosts, nil
}

func listenOnce(ctx context.Context, host string, port int) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return listener.Close()
}
