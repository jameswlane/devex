package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// Constants for default configuration values
const (
	DefaultBaseURL             = "https://registry.devex.sh"
	DefaultTimeout             = 30 * time.Second
	DefaultUserAgent           = "devex-cli/1.0"
	DefaultCacheTTL            = 5 * time.Minute
	MaxPluginNameLength        = 100
	DefaultMaxIdleConns        = 10
	DefaultMaxIdleConnsPerHost = 2
	DefaultIdleConnTimeout     = 30 * time.Second
)

// RegistryError represents an error from the registry API
type RegistryError struct {
	HTTPStatus int
	Message    string
	Err        error
}

func (e *RegistryError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("registry error (HTTP %d): %s: %v", e.HTTPStatus, e.Message, e.Err)
	}
	return fmt.Sprintf("registry error (HTTP %d): %s", e.HTTPStatus, e.Message)
}

func (e *RegistryError) Unwrap() error {
	return e.Err
}

// RegistryClient provides simple, read-only access to the plugin registry API.
// This client connects to a simplified registry API that does not require authentication.
type RegistryClient struct {
	baseURL   string
	client    *http.Client
	userAgent string
	cache     *MemoryCache
	logger    Logger
}

// Close stops the client's cache cleanup goroutine. Call it when a client
// made for one request is done.
func (c *RegistryClient) Close() {
	if c != nil && c.cache != nil {
		c.cache.Close()
	}
}

// RegistryConfig configures the registry client for simple, read-only access
type RegistryConfig struct {
	BaseURL             string        // Base URL of the registry API (defaults to DefaultBaseURL)
	Timeout             time.Duration // HTTP timeout (defaults to DefaultTimeout)
	UserAgent           string        // User agent string (defaults to DefaultUserAgent)
	CacheTTL            time.Duration // Cache TTL (defaults to DefaultCacheTTL)
	Logger              Logger        // Logger for debugging (optional)
	MaxIdleConns        int           // Maximum idle connections (defaults to 10)
	MaxIdleConnsPerHost int           // Maximum idle connections per host (defaults to 2)
	IdleConnTimeout     time.Duration // Idle connection timeout (defaults to 30s)
}

// NewRegistryClient creates a new registry client for simple, read-only access.
// This client connects to a simplified registry API without authentication.
func NewRegistryClient(config RegistryConfig) (*RegistryClient, error) {
	// Validation
	if config.BaseURL == "" {
		config.BaseURL = DefaultBaseURL
	}

	// Validate URL format
	if _, err := url.Parse(config.BaseURL); err != nil {
		return nil, fmt.Errorf("invalid BaseURL: %w", err)
	}

	// Set defaults
	if config.Timeout == 0 {
		config.Timeout = DefaultTimeout
	}
	if config.UserAgent == "" {
		config.UserAgent = DefaultUserAgent
	}

	// Set cache TTL default
	if config.CacheTTL == 0 {
		config.CacheTTL = DefaultCacheTTL
	}

	// Set logger default
	if config.Logger == nil {
		config.Logger = NewDefaultLogger(false)
	}

	// Set connection pooling defaults
	if config.MaxIdleConns == 0 {
		config.MaxIdleConns = DefaultMaxIdleConns
	}
	if config.MaxIdleConnsPerHost == 0 {
		config.MaxIdleConnsPerHost = DefaultMaxIdleConnsPerHost
	}
	if config.IdleConnTimeout == 0 {
		config.IdleConnTimeout = DefaultIdleConnTimeout
	}

	// Create HTTP client with connection pooling
	transport := &http.Transport{
		MaxIdleConns:        config.MaxIdleConns,
		MaxIdleConnsPerHost: config.MaxIdleConnsPerHost,
		IdleConnTimeout:     config.IdleConnTimeout,
	}

	return &RegistryClient{
		baseURL:   strings.TrimSuffix(config.BaseURL, "/"),
		userAgent: config.UserAgent,
		client: &http.Client{
			Timeout:   config.Timeout,
			Transport: transport,
		},
		cache:  NewMemoryCache(config.CacheTTL),
		logger: config.Logger,
	}, nil
}

// Simple registry response structure
type RegistryResponse struct {
	BaseURL     string                    `json:"base_url"`
	Version     string                    `json:"version"`
	LastUpdated string                    `json:"last_updated"`
	Plugins     map[string]PluginMetadata `json:"plugins"`
	// Data holds the plugin list in the registry API's current response shape.
	Data struct {
		Plugins []PluginMetadata `json:"plugins"`
	} `json:"data"`
	Pagination struct {
		TotalPages int `json:"totalPages"`
	} `json:"pagination"`
}

const (
	// registryPageLimit is the largest page size /api/v1/registry serves.
	registryPageLimit = 100
	// maxRegistryPages bounds pagination so a misbehaving server cannot loop forever.
	maxRegistryPages = 100
)

// registryPagePath returns the path of one page of the registry's plugin listing.
func registryPagePath(page int) string {
	return fmt.Sprintf("/api/v1/registry?resource=plugins&limit=%d&page=%d", registryPageLimit, page)
}

// collectRegistryPages decodes the first page of the registry listing, fetches
// any remaining pages, and returns the first page's response with every page's
// plugins. A listing without plugins is an error: it means the response shape
// was not understood, and treating it as an empty registry hides that.
func collectRegistryPages(first []byte, fetchPage func(page int) ([]byte, error)) (*RegistryResponse, map[string]PluginMetadata, error) {
	var resp RegistryResponse
	if err := json.Unmarshal(first, &resp); err != nil {
		return nil, nil, fmt.Errorf("failed to parse registry response: %w", err)
	}
	plugins := resp.pluginMap()
	totalPages := resp.Pagination.TotalPages
	if totalPages > maxRegistryPages {
		return nil, nil, fmt.Errorf("registry listing has %d pages, more than the %d this SDK reads", totalPages, maxRegistryPages)
	}
	for page := 2; page <= totalPages; page++ {
		body, err := fetchPage(page)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to fetch registry page %d: %w", page, err)
		}
		var next RegistryResponse
		if err := json.Unmarshal(body, &next); err != nil {
			return nil, nil, fmt.Errorf("failed to parse registry page %d: %w", page, err)
		}
		if plugins == nil {
			plugins = make(map[string]PluginMetadata)
		}
		for name, plugin := range next.pluginMap() {
			plugins[name] = plugin
		}
	}
	if len(plugins) == 0 {
		return nil, nil, errors.New("registry response contained no plugins")
	}
	return &resp, plugins, nil
}

// pluginMap returns the response's plugins keyed by name, whichever shape the API used.
func (r *RegistryResponse) pluginMap() map[string]PluginMetadata {
	if len(r.Plugins) > 0 || len(r.Data.Plugins) == 0 {
		return r.Plugins
	}
	plugins := make(map[string]PluginMetadata, len(r.Data.Plugins))
	for _, plugin := range r.Data.Plugins {
		plugins[plugin.Name] = plugin
	}
	return plugins
}

// Note: Upload functionality and advanced plugin info not available in simple API

// validatePluginName validates a plugin name to prevent security issues
func validatePluginName(name string) error {
	if name == "" {
		return errors.New("plugin name cannot be empty")
	}

	if len(name) > MaxPluginNameLength {
		return fmt.Errorf("plugin name too long (max %d characters)", MaxPluginNameLength)
	}

	// Check for path traversal attempts
	if strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return fmt.Errorf("invalid plugin name: contains path separators or traversal sequences")
	}

	// Check for absolute paths
	if path.IsAbs(name) {
		return fmt.Errorf("invalid plugin name: absolute paths not allowed")
	}

	// Validate against a safe pattern (alphanumeric, dash, underscore)
	validNamePattern := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-_]*$`)
	if !validNamePattern.MatchString(name) {
		return fmt.Errorf("invalid plugin name: must contain only alphanumeric characters, dashes, and underscores")
	}

	return nil
}

// GetRegistry fetches the complete plugin registry with caching
func (c *RegistryClient) GetRegistry(ctx context.Context) (*PluginRegistry, error) {
	cacheKey := "registry:full"

	// Check cache first
	if cached, found := c.cache.Get(cacheKey); found {
		if registry, ok := cached.(*PluginRegistry); ok {
			c.logger.Debug("registry cache hit")
			return registry, nil
		}
	}

	c.logger.Debug("registry cache miss, fetching from API")
	resp, err := c.simpleRequest(ctx, "GET", registryPagePath(1))
	if err != nil {
		return nil, fmt.Errorf("failed to fetch registry: %w", err)
	}

	registryResp, plugins, err := collectRegistryPages(resp, func(page int) ([]byte, error) {
		return c.simpleRequest(ctx, "GET", registryPagePath(page))
	})
	if err != nil {
		return nil, err
	}

	// Parse the last updated timestamp
	lastUpdated, err := time.Parse(time.RFC3339, registryResp.LastUpdated)
	if err != nil {
		// Use Unix epoch as fallback to avoid downstream time-based logic issues
		// This is a known reference point (January 1, 1970 UTC) that won't break time comparisons
		fallbackTime := time.Unix(0, 0)
		c.logger.Warn("timestamp parsing failed, applying Unix epoch fallback to prevent time logic errors",
			"operation", "parse_registry_timestamp",
			"parse_error", err.Error(),
			"invalid_value", registryResp.LastUpdated,
			"fallback_time", fallbackTime.Format(time.RFC3339),
			"fallback_unix", fallbackTime.Unix(),
			"impact", "registry will appear as very old, may trigger unnecessary updates")
		lastUpdated = fallbackTime
	}

	// Convert to PluginRegistry format
	registry := &PluginRegistry{
		BaseURL:     registryResp.BaseURL,
		Version:     registryResp.Version,
		LastUpdated: lastUpdated,
		Plugins:     plugins,
	}

	// Cache the result
	c.cache.Set(cacheKey, registry)

	return registry, nil
}

// Note: Upload, delete, and stats operations are not supported in the simple API
// These operations may be added in future versions with authentication

// simpleRequest makes a simple request to the registry API
func (c *RegistryClient) simpleRequest(ctx context.Context, method, path string) ([]byte, error) {
	fullURL := c.baseURL + path

	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Add headers
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Try to parse error message from response body
		var errorMsg string
		var errorResp struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(respBody, &errorResp) == nil && errorResp.Error != "" {
			errorMsg = errorResp.Error
		} else {
			errorMsg = string(respBody)
		}

		return nil, &RegistryError{
			HTTPStatus: resp.StatusCode,
			Message:    fmt.Sprintf("%s (URL: %s)", errorMsg, fullURL),
		}
	}

	return respBody, nil
}

// Note: Authentication and rate limiting functions removed
// for simplified API compatibility
