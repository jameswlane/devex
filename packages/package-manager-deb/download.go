package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// downloadDebFile downloads a .deb file from a URL into destination, an
// existing file the caller owns.
func (d *DebInstaller) downloadDebFile(ctx context.Context, url, destination string) error {
	// Validate URL
	if err := d.validateURL(url); err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}

	tmpFile, err := os.OpenFile(destination, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("failed to open download destination: %w", err)
	}
	defer func() { _ = tmpFile.Close() }()

	d.logger.Debug(fmt.Sprintf("Downloading to temporary file: %s", tmpFile.Name()))

	// Download the file with proper context propagation
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	client := &http.Client{Transport: downloadTransport{},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect downgrade from https to %s", req.URL.Scheme)
			}
			_, err := d.validateURLOrigin(req.URL.String())
			return err
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed with status: %s", resp.Status)
	}

	contentType := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	// A URL that names a .deb file keeps its old behaviour: hosts such as
	// GitHub redirect it to an opaque storage URL served as octet-stream. Only
	// a ?format=deb redirector must resolve to a .deb path or a Debian package
	// content type.
	if !strings.HasSuffix(strings.ToLower(req.URL.Path), ".deb") {
		finalPath := ""
		if resp.Request != nil && resp.Request.URL != nil {
			finalPath = strings.ToLower(resp.Request.URL.Path)
		}
		if !strings.HasSuffix(finalPath, ".deb") && !d.isExplicitDebContentType(contentType) {
			return fmt.Errorf("resolved download URL does not point to a .deb package")
		}
	}
	if contentType != "" && !d.isValidDebContentType(contentType) {
		d.logger.Warning("Unexpected content type: %s", contentType)
	}

	// Copy the response body to the file
	_, err = io.Copy(tmpFile, resp.Body)
	if err != nil {
		return fmt.Errorf("failed to save file: %w", err)
	}

	d.logger.Debug(fmt.Sprintf("Successfully downloaded package to: %s", tmpFile.Name()))
	return tmpFile.Close()
}

// extractPackage extracts a .deb package to a target directory
func (d *DebInstaller) extractPackage(ctx context.Context, debFile, targetDir string) error {
	// Create target directory if it doesn't exist
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return fmt.Errorf("failed to create target directory: %w", err)
	}

	d.logger.Printf("Extracting %s to %s\n", debFile, targetDir)

	// Get absolute paths
	absDebFile, err := filepath.Abs(debFile)
	if err != nil {
		return fmt.Errorf("failed to get absolute path: %w", err)
	}

	absTargetDir, err := filepath.Abs(targetDir)
	if err != nil {
		return fmt.Errorf("failed to get absolute path: %w", err)
	}

	// Extract the package
	if err := sdk.ExecCommandWithContext(ctx, false, "dpkg-deb", "-x", absDebFile, absTargetDir); err != nil {
		return fmt.Errorf("failed to extract package: %w", err)
	}

	d.logger.Success("Successfully extracted package to %s", targetDir)
	return nil
}

// cleanupTempFile safely removes temporary files
func (d *DebInstaller) cleanupTempFile(filename string) {
	if err := os.Remove(filename); err != nil {
		d.logger.Warning("Failed to remove temporary file %s: %v", filename, err)
	} else {
		d.logger.Debug(fmt.Sprintf("Cleaned up temporary file: %s", filename))
	}
}

// isExplicitDebContentType checks if the content type explicitly identifies a .deb package.
func (d *DebInstaller) isExplicitDebContentType(contentType string) bool {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "application/vnd.debian.binary-package",
		"application/x-deb",
		"application/x-debian-package":
		return true
	default:
		return false
	}
}

// isValidDebContentType checks if the content type indicates a .deb file
func (d *DebInstaller) isValidDebContentType(contentType string) bool {
	if d.isExplicitDebContentType(contentType) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(contentType), "application/octet-stream")
}

// isLocalFile checks if the given path refers to a local file
func (d *DebInstaller) isLocalFile(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Select the proxy independently for each redirect. Freeze that choice on
// the clone so a proxy exception can never carry over to a direct hop.
type downloadTransport struct{}

func (downloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
