package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	// MaxURLLength defines the maximum allowed URL length
	MaxURLLength = 2048

	// MaxAppNameLength defines the maximum allowed application name length
	MaxAppNameLength = 100
)

// ValidateURL validates URL format and basic security checks
func (p *CurlpipePlugin) ValidateURL(inputURL string) error {
	if inputURL == "" {
		return fmt.Errorf("URL cannot be empty")
	}

	if strings.HasPrefix(inputURL, "-") {
		return fmt.Errorf("URL cannot start with a dash or flag: %s", inputURL)
	}

	if len(inputURL) > MaxURLLength {
		return fmt.Errorf("URL too long (max %d characters)", MaxURLLength)
	}

	// Check for null bytes and dangerous control characters
	for _, r := range inputURL {
		if r == 0 || (r < 32 && r != 9 && r != 10 && r != 13) {
			return fmt.Errorf("URL contains invalid characters")
		}
	}

	// Check for shell metacharacters that could be dangerous
	dangerousChars := []string{";", "&", "|", "`", "$", "(", ")", "<", ">", "\\", "'", "\"", "\n", "\r", " "}
	for _, char := range dangerousChars {
		if strings.Contains(inputURL, char) {
			return fmt.Errorf("URL contains potentially dangerous character: %s", char)
		}
	}

	// Parse URL
	parsedURL, err := url.Parse(inputURL)
	if err != nil {
		return fmt.Errorf("invalid URL format: %w", err)
	}

	// Validate scheme - HTTPS only
	if parsedURL.Scheme != "https" {
		return fmt.Errorf("only HTTPS URLs are allowed")
	}

	// Validate hostname
	if parsedURL.Host == "" {
		return fmt.Errorf("URL must have a valid hostname")
	}

	return nil
}

// validateAppName validates application names
func (p *CurlpipePlugin) validateAppName(appName string) error {
	if appName == "" {
		return fmt.Errorf("application name cannot be empty")
	}

	if len(appName) > MaxAppNameLength {
		return fmt.Errorf("application name too long (max %d characters)", MaxAppNameLength)
	}

	// Check for null bytes and dangerous control characters
	for _, r := range appName {
		if r == 0 || (r < 32 && r != 9 && r != 10 && r != 13) {
			return fmt.Errorf("application name contains invalid characters")
		}
	}

	// Application names should contain only valid characters
	validNameRegex := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	if !validNameRegex.MatchString(appName) {
		return fmt.Errorf("invalid application name format: must start with alphanumeric and contain only letters, numbers, dots, hyphens, and underscores")
	}

	// Check for shell metacharacters that could be used for command injection
	dangerousChars := []string{";", "&", "|", "`", "$", "(", ")", "<", ">", "\\"}
	for _, char := range dangerousChars {
		if strings.Contains(appName, char) {
			return fmt.Errorf("application name contains potentially dangerous character: %s", char)
		}
	}

	return nil
}
