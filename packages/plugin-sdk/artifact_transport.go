package sdk

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ArtifactTransport connects to public addresses only, unless the environment
// names a proxy for the request. It selects the proxy independently for each
// redirect and freezes that choice on the clone, so a proxy exception can never
// carry over to a direct hop.
type ArtifactTransport struct{}

// RoundTrip sends one request.
func (ArtifactTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport.RoundTrip(req)
	}
	transport := base.Clone()
	transport.DisableKeepAlives = true
	if transport.Proxy != nil {
		proxy, err := transport.Proxy(req)
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(proxy)
		if proxy != nil {
			// With a fixed proxy the transport dials only that proxy.
			return transport.RoundTrip(req)
		}
	}
	dialer := net.Dialer{Timeout: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		addr, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if privateAddress(addr.Addr()) {
			return fmt.Errorf("access to private IP address %s is not allowed", addr.Addr())
		}
		return nil
	}}
	transport.DialTLS = nil //nolint:staticcheck // A legacy TLS hook would bypass the guarded dialer.
	transport.DialTLSContext = nil
	transport.DialContext = dialer.DialContext
	return transport.RoundTrip(req)
}

func privateAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}
