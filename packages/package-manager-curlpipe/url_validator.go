package main

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Trusted domains for curl pipe installations
var trustedDomains = []string{
	"get.docker.com",
	"sh.rustup.rs",
	"raw.githubusercontent.com",
	"github.com",
	"install.python-poetry.org",
	"mise.jdx.dev",
	"mise.run",
	"get.pnpm.io",
	"get.helm.sh",
	"install.k3s.io",
	"get.k3s.io",
	"installer.id",
	"sh.brew.sh",
	"deno.land",
	"bun.sh",
	"claude.ai",
	"opencode.ai",
	"code.kimi.com",
	"chatgpt.com",
	"zed.dev",
	"herdr.dev",
	"t3.codes",
	"tailscale.com",
	"www.codebuddy.cn",
	"app.factory.ai",
	"x.ai",
	"qoder.com",
	"qwen-code-assets.oss-cn-hangzhou.aliyuncs.com",
	"ai.snowflake.com",
	"ampcode.com",
	"autohand.ai",
	"cli.devin.ai",
	"cli.kiro.dev",
	"cursor.com",
	"dev.meta.ai",
	"fx.sh",
	"harnlang.com",
	"junie.jetbrains.com",
	"kilo.ai",
}

// GetTrustedDomains returns the list of trusted domains
func (p *CurlpipePlugin) GetTrustedDomains() []string {
	return trustedDomains
}

// ValidateScriptURL validates the format of a script URL
func (p *CurlpipePlugin) ValidateScriptURL(scriptURL string) error {
	if err := p.ValidateURL(scriptURL); err != nil {
		return err
	}

	parsedURL, err := url.Parse(scriptURL)
	if err != nil {
		return fmt.Errorf("invalid URL format: %w", err)
	}

	return validateDownloadURL(parsedURL)
}

func validateDownloadURL(parsedURL *url.URL) error {
	if parsedURL.Scheme != "https" {
		return fmt.Errorf("URL must use HTTPS protocol")
	}
	hostname := strings.ToLower(strings.TrimSuffix(parsedURL.Hostname(), "."))
	if hostname == "" {
		return fmt.Errorf("URL must have a valid hostname")
	}
	ip, _ := netip.ParseAddr(hostname)
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") || ip.Unmap().IsLoopback() {
		return fmt.Errorf("access to localhost is not allowed")
	}
	if privateAddress(ip) {
		return fmt.Errorf("access to private IP ranges is not allowed")
	}
	// curl reads names such as 2130706433, 127.1 and 0x7f.1 as IPv4 addresses
	// and ignores --resolve for them. No real top-level domain is a number.
	label := hostname[strings.LastIndex(hostname, ".")+1:]
	if _, err := strconv.ParseUint(label, 0, 64); !ip.IsValid() && (err == nil || strings.Trim(label, "0123456789") == "") {
		return fmt.Errorf("invalid IP address %q", hostname)
	}

	return nil
}

// validateTrustedDomain checks if a URL is from a trusted domain
func (p *CurlpipePlugin) validateTrustedDomain(scriptURL string) error {
	parsedURL, err := url.Parse(scriptURL)
	if err != nil {
		return fmt.Errorf("failed to parse URL: %w", err)
	}

	host := parsedURL.Host

	// Check if host matches any trusted domain
	for _, trusted := range trustedDomains {
		if host == trusted || strings.HasSuffix(host, "."+trusted) {
			return nil
		}
	}

	return fmt.Errorf("domain '%s' is not in the trusted domains list", host)
}

// IsTrustedDomain checks if a domain is in the trusted list
func (p *CurlpipePlugin) IsTrustedDomain(domain string) bool {
	for _, trusted := range trustedDomains {
		if domain == trusted || strings.HasSuffix(domain, "."+trusted) {
			return true
		}
	}
	return false
}

// ValidateDomainName validates domain name format
func (p *CurlpipePlugin) ValidateDomainName(domain string) error {
	if domain == "" {
		return fmt.Errorf("domain cannot be empty")
	}

	if len(domain) > 253 {
		return fmt.Errorf("domain too long (max 253 characters)")
	}

	// Basic domain validation
	if strings.Contains(domain, "..") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return fmt.Errorf("invalid domain format")
	}

	// Check for valid characters
	for _, r := range domain {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' {
			return fmt.Errorf("domain contains invalid characters")
		}
	}

	return nil
}

func privateAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}
