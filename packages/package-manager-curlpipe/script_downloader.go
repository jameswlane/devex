package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"golang.org/x/net/http/httpproxy"
)

var lookupIP = net.DefaultResolver.LookupNetIP

// curlProxy picks the proxy curl would, including ALL_PROXY, which net/http ignores.
var curlProxy = func(req *http.Request) (*url.URL, error) {
	config := httpproxy.FromEnvironment()
	if config.HTTPSProxy == "" {
		config.HTTPSProxy = cmp.Or(os.Getenv("all_proxy"), os.Getenv("ALL_PROXY"))
	}
	return config.ProxyFunc()(req.URL)
}

// handlePreview downloads and displays a script before execution
func (p *CurlpipePlugin) handlePreview(ctx context.Context, _ *sdk.CommandContext, items []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var urls []string
	for _, item := range items {
		urls = append(urls, item.effectiveURLs()...)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("no URL specified")
	}

	if len(items) > 1 || len(urls) > 1 {
		return nil, fmt.Errorf("preview takes one URL")
	}
	scriptURL := urls[0]

	// Validate URL format
	if err := p.ValidateScriptURL(scriptURL); err != nil {
		return nil, fmt.Errorf("invalid URL '%s': %w", scriptURL, err)
	}

	// Validate trusted domain
	if err := p.validateTrustedDomain(scriptURL); err != nil {
		p.logger.Printf("⚠️  Warning: Untrusted domain - %v\n", err)
		confirmed, err := p.confirmUntrustedPreview()
		if err != nil {
			return nil, err
		}
		if !confirmed {
			return []sdk.Result{{Item: items[0].itemID(), Status: sdk.StatusSkipped}}, nil
		}
	}

	p.logger.Printf("Downloading and previewing script from: %s\n", scriptURL)
	p.logger.Printf("%s\n", strings.Repeat("=", 60))

	// Download and display the script
	if err := p.downloadScript(ctx, scriptURL); err != nil {
		return nil, fmt.Errorf("failed to download script from '%s': %w", scriptURL, err)
	}

	p.logger.Printf("%s\n", strings.Repeat("=", 60))
	p.logger.Printf("End of script preview from: %s\n", scriptURL)
	return []sdk.Result{{Item: items[0].itemID(), Status: sdk.StatusInstalled}}, nil
}

// downloadWithCurl pins one validated hop at a time and never lets curl follow
// a redirect itself. The curlrc is not read: every hop is a new curl, which
// would send credentials from it to whatever host a redirect names.
func downloadWithCurl(ctx context.Context, source, destination string) (err error) {
	defer func() {
		if err != nil {
			_ = os.Remove(destination)
		}
	}()
	for hop := 0; hop <= 10; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return err
		}
		if err := validateDownloadURL(req.URL); err != nil {
			return err
		}
		args := []string{"-q", "-o", destination, "-fsS", "--globoff", "--no-location", "--max-filesize", strconv.FormatInt(maxDownloadSize, 10), "-w", "%{http_code} %{redirect_url}"}
		proxy, err := curlProxy(req)
		if err != nil {
			return err
		}
		if proxy == nil {
			host := req.URL.Hostname()
			port := req.URL.Port()
			if port == "" {
				port = "443"
			}
			ips, err := lookupIP(ctx, "ip", host)
			if err != nil {
				return fmt.Errorf("resolve %s: %w", host, err)
			}
			if len(ips) == 0 {
				return fmt.Errorf("no addresses for %s", host)
			}
			addresses := make([]string, 0, len(ips))
			for _, ip := range ips {
				if privateAddress(ip) {
					return fmt.Errorf("access to private IP address %s is not allowed", ip.Unmap())
				}
				addr := ip.Unmap().String()
				if ip.Unmap().Is6() {
					addr = "[" + addr + "]"
				}
				addresses = append(addresses, addr)
			}
			args = append(args, "--noproxy", "*")
			// curl connects to a literal address as given; only names need a pin.
			if _, err := netip.ParseAddr(host); err != nil {
				args = append(args, "--resolve", host+":"+port+":"+strings.Join(addresses, ","))
			}
		} else {
			args = append(args, "--noproxy", "")
		}
		// A redirect followed by an empty success must never reuse the old body.
		out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		cmd := sdk.NewCommandContext(ctx, "curl", append(args, "--", source)...)
		if proxy != nil {
			// Match Go's proxy selection even if curl would prefer another env var.
			cmd.Env = append(cmd.Environ(), "https_proxy="+proxy.String())
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("curl: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		code, target, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
		status, err := strconv.Atoi(code)
		if err != nil {
			return fmt.Errorf("invalid HTTP status from curl: %q", code)
		}
		if status >= 200 && status < 300 {
			return nil
		}
		if status < 300 || status >= 400 || target == "" {
			return fmt.Errorf("unexpected HTTP status %d", status)
		}
		source = target
	}
	return fmt.Errorf("stopped after 10 redirects")
}

// downloadScript prints only a completed, validated preview.
func (p *CurlpipePlugin) downloadScript(ctx context.Context, scriptURL string) error {
	content, err := p.DownloadScriptToString(ctx, scriptURL)
	if err != nil {
		return err
	}
	p.logger.Printf("%s", content)
	return nil
}

// DownloadScriptToString downloads a script and returns its content as a string.
func (p *CurlpipePlugin) DownloadScriptToString(ctx context.Context, scriptURL string) (string, error) {
	f, err := os.CreateTemp("", "curlpipe-preview-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := downloadWithCurl(ctx, scriptURL, f.Name()); err != nil {
		return "", fmt.Errorf("failed to download script: %w", err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		return "", err
	}
	return p.SanitizeScriptContent(string(data)), nil
}

// confirmUntrustedPreview prompts user for confirmation to preview untrusted scripts
func (p *CurlpipePlugin) confirmUntrustedPreview() (bool, error) {
	p.logger.Printf("Continue anyway? (y/N): ")
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return false, fmt.Errorf("preview cancelled by user")
	}
	response := strings.TrimSpace(scanner.Text())
	return strings.EqualFold(response, "y") || strings.EqualFold(response, "yes"), nil
}

// SanitizeScriptContent sanitizes script content for safe display
func (p *CurlpipePlugin) SanitizeScriptContent(content string) string {
	// Remove null bytes
	content = strings.ReplaceAll(content, "\x00", "")

	// Limit content length for preview (max 50KB)
	const maxPreviewLength = 50 * 1024
	if len(content) > maxPreviewLength {
		content = content[:maxPreviewLength] + "\n\n...[Content truncated for safety - script is longer than 50KB]"
	}

	return content
}
