package main

import (
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// MaxPackageNameLength defines the maximum allowed package name length
	MaxPackageNameLength = 100

	// MaxFilePathLength defines the maximum allowed file path length
	MaxFilePathLength = 4096

	// MaxURLLength defines the maximum allowed URL length
	MaxURLLength = 2048
)

// validatePackageName validates package names to prevent command injection
func (d *DebInstaller) validatePackageName(packageName string) error {
	// Basic package name validation
	if packageName == "" {
		return fmt.Errorf("package name cannot be empty")
	}

	if len(packageName) > MaxPackageNameLength {
		return fmt.Errorf("package name too long (max %d characters)", MaxPackageNameLength)
	}

	// Check for null bytes and control characters
	for _, r := range packageName {
		if r == 0 || (r < 32 && r != 9 && r != 10 && r != 13) { // Allow tab, LF, CR
			return fmt.Errorf("package name contains invalid characters")
		}
	}

	// Debian package name validation
	// Package names must consist of lowercase letters (a-z), digits (0-9),
	// plus (+) and minus (-) signs, and periods (.)
	validPackageNameRegex := regexp.MustCompile(`^[a-z0-9+.-]+$`)
	if !validPackageNameRegex.MatchString(packageName) {
		return fmt.Errorf("invalid package name format: must contain only lowercase letters, digits, +, -, and")
	}

	// Package names cannot start with a hyphen or period
	if strings.HasPrefix(packageName, "-") || strings.HasPrefix(packageName, ".") {
		return fmt.Errorf("package name cannot start with - or")
	}

	return nil
}

// validateFilePath validates file paths to prevent directory traversal and other attacks
func (d *DebInstaller) validateFilePath(filePath string) error {
	if filePath == "" {
		return fmt.Errorf("file path cannot be empty")
	}

	if len(filePath) > MaxFilePathLength {
		return fmt.Errorf("file path too long (max %d characters)", MaxFilePathLength)
	}

	// Check for null bytes
	if strings.Contains(filePath, "\x00") {
		return fmt.Errorf("file path contains null bytes")
	}

	// Resolve the path to check for directory traversal
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return fmt.Errorf("failed to resolve absolute path: %w", err)
	}

	// Basic directory traversal protection
	if strings.Contains(absPath, "..") {
		return fmt.Errorf("file path contains directory traversal")
	}

	// For .deb files, check if they exist and have proper extension
	if strings.HasSuffix(strings.ToLower(filePath), ".deb") {
		if _, err := os.Stat(filePath); err != nil {
			return fmt.Errorf("package file does not exist: %s", filePath)
		}
	}

	return nil
}

// validateURL validates URLs for downloading packages.
func (d *DebInstaller) validateURL(rawURL string) error {
	parsedURL, err := d.validateURLOrigin(rawURL)
	if err != nil {
		return err
	}

	// Accept direct .deb paths and explicit ?format=deb redirect endpoints
	// (such as LM Studio's official download redirector); downloadDebFile
	// verifies every redirect hop and the final artifact URL or content type.
	if !strings.HasSuffix(strings.ToLower(parsedURL.Path), ".deb") &&
		!strings.EqualFold(parsedURL.Query().Get("format"), "deb") {
		return fmt.Errorf("URL must point to a .deb file")
	}

	return nil
}

// validateURLOrigin enforces scheme, host, length, and non-local/non-private-IP checks.
func (d *DebInstaller) validateURLOrigin(rawURL string) (*url.URL, error) {
	if rawURL == "" {
		return nil, fmt.Errorf("URL cannot be empty")
	}

	if len(rawURL) > MaxURLLength {
		return nil, fmt.Errorf("URL too long (max %d characters)", MaxURLLength)
	}

	// Parse the URL
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL format: %w", err)
	}

	// Only allow HTTP and HTTPS
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return nil, fmt.Errorf("only HTTP and HTTPS URLs are allowed")
	}

	hostname := strings.ToLower(parsedURL.Hostname())
	if hostname == "" {
		return nil, fmt.Errorf("URL must have a valid hostname")
	}
	ip, _ := netip.ParseAddr(hostname)
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") || ip.Unmap().IsLoopback() {
		return nil, fmt.Errorf("access to localhost is not allowed")
	}
	if privateAddress(ip) {
		return nil, fmt.Errorf("access to private IP ranges is not allowed")
	}

	return parsedURL, nil
}

func privateAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}
