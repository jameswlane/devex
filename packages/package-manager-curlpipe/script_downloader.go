package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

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

	scriptURL := urls[0]

	// Validate URL format
	if err := p.ValidateScriptURL(scriptURL); err != nil {
		return nil, fmt.Errorf("invalid URL '%s': %w", scriptURL, err)
	}

	// Validate trusted domain
	if err := p.validateTrustedDomain(scriptURL); err != nil {
		p.logger.Printf("⚠️  Warning: Untrusted domain - %v\n", err)
		if !p.confirmUntrustedPreview() {
			return nil, fmt.Errorf("preview cancelled by user")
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
	return []sdk.Result{{Item: scriptURL, Status: sdk.StatusInstalled}}, nil
}

// downloadScript downloads a script from the given URL
func (p *CurlpipePlugin) downloadScript(ctx context.Context, scriptURL string) error {
	// Use curl to download the script content safely
	return sdk.ExecCommandWithContext(ctx, false, "curl", "-fsSL", "--", scriptURL)
}

// DownloadScriptToString downloads a script and returns its content as a string
func (p *CurlpipePlugin) DownloadScriptToString(ctx context.Context, scriptURL string) (string, error) {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "curl", "-fsSL", "--", scriptURL)
	if err != nil {
		return "", fmt.Errorf("failed to download script: %w", err)
	}

	return p.SanitizeScriptContent(output), nil
}

// confirmUntrustedPreview prompts user for confirmation to preview untrusted scripts
func (p *CurlpipePlugin) confirmUntrustedPreview() bool {
	p.logger.Printf("Continue anyway? (y/N): ")
	var response string
	_, _ = fmt.Scanln(&response)
	return strings.ToLower(response) == "y" || strings.ToLower(response) == "yes"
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

// CheckCurlAvailability checks if curl is available on the system
func (p *CurlpipePlugin) CheckCurlAvailability() error {
	if !sdk.CommandExists("curl") {
		return fmt.Errorf("curl is not installed or not available in PATH")
	}
	return nil
}
