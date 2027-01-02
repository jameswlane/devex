package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"text/tabwriter"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/installretry"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/redact"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultRegistryURL Default plugin registry URL - you would host this
	DefaultRegistryURL = "https://registry.devex.sh"
	// BootstrapCacheDuration Cache duration for bootstrap initialization
	BootstrapCacheDuration = 24 * time.Hour
)

// BootstrapCache stores cached bootstrap results
type BootstrapCache struct {
	mu            sync.RWMutex
	platformCache *platform.Platform
	platformTime  time.Time
	pluginsCache  []string
	pluginsTime   time.Time
}

// getCachedPlatform returns cached platform if valid, nil otherwise
func (c *BootstrapCache) getCachedPlatform() *platform.Platform {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.platformCache != nil && time.Since(c.platformTime) < BootstrapCacheDuration {
		return c.platformCache
	}
	return nil
}

// setCachedPlatform stores platform in cache
func (c *BootstrapCache) setCachedPlatform(p *platform.Platform) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.platformCache = p
	c.platformTime = time.Now()
}

// getCachedPlugins returns cached required plugins if valid, nil otherwise
func (c *BootstrapCache) getCachedPlugins() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.pluginsCache != nil && time.Since(c.pluginsTime) < BootstrapCacheDuration {
		// Return a copy to prevent external modification
		plugins := make([]string, len(c.pluginsCache))
		copy(plugins, c.pluginsCache)
		return plugins
	}
	return nil
}

// setCachedPlugins stores required plugins in cache
func (c *BootstrapCache) setCachedPlugins(plugins []string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.pluginsCache = make([]string, len(plugins))
	copy(c.pluginsCache, plugins)
	c.pluginsTime = time.Now()
}

// PluginProgressEvent reports progress for one required plugin.
type PluginProgressEvent = sdk.PluginProgressEvent

// PluginProgressCallback receives required-plugin progress events.
type PluginProgressCallback = sdk.PluginProgressCallback

// PluginBootstrap handles the automatic plugin discovery and loading
type PluginBootstrap struct {
	homeDir        string
	detector       *platform.Detector
	downloader     *sdk.Downloader
	manager        *sdk.ExecutableManager
	platform       *platform.Platform
	skipDownload   bool
	cache          *BootstrapCache
	downloadErrors map[string]error
	// pluginSettings holds the `plugins:` section of the user's
	// configuration, keyed by plugin name. Every request carries its
	// plugin's block, and `enabled: false` stops the plugin running.
	pluginSettings map[string]map[string]any
	schemas        *pluginschema.Store
}

// GetRegistryURL returns the plugin registry URL from environment or default
func GetRegistryURL() string {
	// Check environment variable first
	if url := os.Getenv("DEVEX_PLUGIN_REGISTRY_URL"); url != "" {
		return url
	}

	// Check for registry URL in config file
	if configURL := getRegistryURLFromConfig(); configURL != "" {
		return configURL
	}

	// Fall back to default
	return DefaultRegistryURL
}

// getRegistryURLFromConfig attempts to read registry URL from config file
func getRegistryURLFromConfig() string {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return ""
	}

	// Check for config file
	configPath := filepath.Join(devexpaths.ForHome(identity.HomeDir).Config, "config.yaml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}

	// Parse YAML properly to extract registry URL
	var config struct {
		PluginRegistryURL string `yaml:"plugin_registry_url"`
	}

	if err := yaml.Unmarshal(data, &config); err != nil {
		// If YAML parsing fails, return empty string (fallback to default)
		return ""
	}

	if config.PluginRegistryURL != "" {
		return config.PluginRegistryURL
	}

	return ""
}

// configuredPluginSettings is the `plugins:` section of the loaded
// configuration. Commands build a plugin bootstrap in a dozen places, and each
// one must honour a plugin the user disabled and send the block the user
// configured, so the loaded sections are recorded once and every bootstrap
// starts from them.
var (
	configuredPluginSettingsMu sync.RWMutex
	configuredPluginSettings   map[string]map[string]any
)

// SetConfiguredPluginSettings records the loaded `plugins:` section for every
// plugin bootstrap built afterwards. The CLI calls it once, while loading the
// configuration.
func SetConfiguredPluginSettings(settings map[string]map[string]any) {
	configuredPluginSettingsMu.Lock()
	defer configuredPluginSettingsMu.Unlock()
	configuredPluginSettings = settings
}

func defaultPluginSettings() map[string]map[string]any {
	configuredPluginSettingsMu.RLock()
	defer configuredPluginSettingsMu.RUnlock()
	return configuredPluginSettings
}

// NewPluginBootstrap creates a new plugin bootstrap instance
func NewPluginBootstrap(skipDownload bool) (*PluginBootstrap, error) {
	return newPluginBootstrap(sdk.NewPrivilegeResolver(), skipDownload, func(homeDir string) string { return devexpaths.ForHome(homeDir).Plugins() })
}

func newPluginBootstrap(resolver sdk.PrivilegeResolver, skipDownload bool, pluginDirFor func(homeDir string) string) (*PluginBootstrap, error) {
	identity, err := resolver.ResolveUser(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get user home directory: %w", err)
	}

	homeDir := identity.HomeDir
	// Verify the home directory is accessible
	if _, err := os.Stat(homeDir); err != nil {
		return nil, fmt.Errorf("failed to get user home directory: home directory not accessible: %w", err)
	}

	pluginDir := pluginDirFor(homeDir)

	// Get registry URL with fallback to default
	registryURL := GetRegistryURL()

	// Log the registry URL being used (only in non-test mode)
	if !log.IsTestMode() && registryURL != DefaultRegistryURL {
		log.Info("Using custom plugin registry", "url", registryURL)
	}

	downloader := sdk.NewSecureDownloader(sdk.DownloaderConfig{
		RegistryURL: registryURL, PluginDir: pluginDir,
		CacheDir:        filepath.Join(sdk.PathsForHome(homeDir).Cache, "plugins"),
		VerifyChecksums: true, PublicKeyPath: viper.GetString("plugin.public-key"),
	})
	// Unix sudo elevation runs as root on behalf of SUDO_USER and must chown
	// downloaded plugins back to the invoking account; Windows elevation runs
	// under the user's own SID without Unix numeric UID/GID ownership transfer.
	if resolver.Elevated && runtime.GOOS != "windows" && identity.UID != "0" {
		if err := downloader.SetInstallOwner(*identity); err != nil {
			return nil, err
		}
	}
	if !skipDownload {
		if err := downloader.PrepareInstallDirectory(); err != nil {
			return nil, fmt.Errorf("failed to create plugin directory: %w", err)
		}
	}

	// Configure downloader to use CLI logger adapter
	// In test mode, silence stdout but still log to file
	// In production, log everything to file (silent mode for TUI compatibility)
	loggerAdapter := NewSDKLoggerAdapter(true) // Always silent to avoid TUI conflicts
	downloader.SetLogger(loggerAdapter)

	b := &PluginBootstrap{
		homeDir:        homeDir,
		detector:       platform.NewDetector(),
		downloader:     downloader,
		manager:        sdk.NewExecutableManager(pluginDir),
		skipDownload:   skipDownload,
		cache:          &BootstrapCache{},
		pluginSettings: defaultPluginSettings(),
	}
	b.schemas = pluginschema.NewStore(homeDir, b)
	// Every caller of the manager, including setup's direct use of it, is
	// kept from discovering or running plugins the organization policy denies.
	b.manager.SetPluginFilter(b.checkOrgPolicy)
	return b, nil
}

// KeepNoSchemas stops b from writing the schemas it reads to the cache.
func (b *PluginBootstrap) KeepNoSchemas() {
	b.schemas = pluginschema.NewReadOnlyStore(b.homeDir, b)
}

// Initialize performs the complete plugin bootstrap process with caching
func (b *PluginBootstrap) Initialize(ctx context.Context) error {
	return b.InitializeWithProgress(ctx, nil)
}

// InitializeWithProgress performs plugin bootstrap and reports per-plugin download progress.
func (b *PluginBootstrap) InitializeWithProgress(ctx context.Context, progress sdk.PluginProgressCallback) error {
	return b.initialize(ctx, progress, !b.skipDownload)
}

// InitializeOnDemand discovers installed plugins without refreshing them.
// Missing providers are still downloaded at their first use.
func (b *PluginBootstrap) InitializeOnDemand(ctx context.Context) error {
	return b.initialize(ctx, nil, false)
}

func (b *PluginBootstrap) initialize(ctx context.Context, progress sdk.PluginProgressCallback, download bool) error {
	// Try to get cached platform first
	platform := b.cache.getCachedPlatform()
	if platform == nil {
		// Cache miss - detect platform
		var err error
		platform, err = b.detector.DetectPlatform() //nolint:contextcheck // Platform detection doesn't require context
		if err != nil {
			return fmt.Errorf("failed to detect platform: %w", err)
		}
		// Cache the detected platform
		b.cache.setCachedPlatform(platform)
		log.Debug("Platform detection cached")
	} else {
		log.Debug("Using cached platform detection")
	}
	b.platform = platform

	// Download required plugins (unless skipped)
	if download {
		// Try to get cached required plugins
		requiredPlugins := b.cache.getCachedPlugins()
		if requiredPlugins == nil {
			// Cache miss - get required plugins
			requiredPlugins = platform.GetRequiredPlugins()
			// Cache the required plugins list
			b.cache.setCachedPlugins(requiredPlugins)
			log.Debug("Required plugins list cached")
		} else {
			log.Debug("Using cached required plugins list")
		}

		// Denied plugins are skipped rather than failing every command; running
		// or installing them is still refused at the point of use.
		allowedPlugins := make([]string, 0, len(requiredPlugins))
		for _, pluginName := range requiredPlugins {
			if err := b.checkOrgPolicy(pluginName); err != nil {
				var violation *security.PolicyViolationError
				if !errors.As(err, &violation) {
					return err
				}
				log.Warn("Skipping plugin denied by organization policy", "plugin", pluginName, "error", err)
				continue
			}
			allowedPlugins = append(allowedPlugins, pluginName)
		}
		requiredPlugins = allowedPlugins
		if err := b.downloader.DownloadRequiredPluginsWithContextAndProgress(ctx, requiredPlugins, progress); err != nil {
			b.recordDownloadErrors(err)
			var unavailableErr *sdk.RegistryUnavailableError
			if errors.As(err, &unavailableErr) {
				for _, pluginName := range requiredPlugins {
					if _, recorded := b.downloadErrors[pluginName]; !recorded {
						b.downloadErrors[pluginName] = &sdk.DownloadError{Plugin: pluginName, Err: unavailableErr}
					}
				}
			}
			// Continue anyway - commands that do not need these plugins remain available.
		}
	}

	// Discover and load available plugins
	if err := b.manager.DiscoverPluginsWithContext(ctx); err != nil {
		return fmt.Errorf("failed to discover plugins: %w", err)
	}
	b.refreshProviders(ctx)

	return nil
}

// GetManager returns the plugin manager
func (b *PluginBootstrap) GetManager() *sdk.ExecutableManager {
	return b.manager
}

// GetAvailablePlugins returns available plugins from registry
func (b *PluginBootstrap) GetAvailablePlugins(ctx context.Context) (map[string]sdk.PluginMetadata, error) {
	return b.downloader.GetAvailablePlugins(ctx)
}

// ErrPluginNotInstalled and ErrPluginOutdated mark an EnsurePlugin failure
// where the plugin is missing or too old and DevEx may not download it, so a
// caller can replace the message with its own hint.
var (
	ErrPluginNotInstalled = errors.New("plugin is not installed")
	ErrPluginOutdated     = errors.New("plugin is older than required")
)

// pluginError keeps err's message and also matches kind with errors.Is.
type pluginError struct{ err, kind error }

func (e pluginError) Error() string   { return e.err.Error() }
func (e pluginError) Unwrap() []error { return []error{e.err, e.kind} }

func markPluginError(kind, err error) error { return pluginError{err: err, kind: kind} }

// EnsurePluginWithContext returns an installed plugin, downloading and verifying
// a missing plugin before rediscovery. Installed plugins never require network access.
func (b *PluginBootstrap) EnsurePluginWithContext(ctx context.Context, pluginName string) (sdk.PluginMetadata, error) {
	if err := ValidatePluginName(pluginName); err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("invalid plugin name: %w", err)
	}
	if err := b.checkOrgPolicy(pluginName); err != nil {
		return sdk.PluginMetadata{}, err
	}
	if err := ctx.Err(); err != nil {
		return sdk.PluginMetadata{}, err
	}
	if err := b.manager.DiscoverPluginsWithContext(ctx); err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("discover plugin %s: %w", pluginName, err)
	}
	if plugin, installed := b.manager.ListPluginsWithContext(ctx)[pluginName]; installed {
		return plugin, nil
	}
	if viper.GetBool("offline") {
		return sdk.PluginMetadata{}, markPluginError(ErrPluginNotInstalled, fmt.Errorf("plugin %s is not installed and downloads are disabled by --offline; run 'devex plugin install %s' while online, then retry setup", pluginName, pluginName))
	}
	if b.skipDownload || viper.GetBool("skip-plugin-download") {
		return sdk.PluginMetadata{}, markPluginError(ErrPluginNotInstalled, fmt.Errorf("plugin %s is not installed and downloads are disabled by skip-plugin-download; retry setup without --skip-plugin-download or run 'devex plugin install %s' first", pluginName, pluginName))
	}
	if b.downloader == nil {
		return sdk.PluginMetadata{}, markPluginError(ErrPluginNotInstalled, fmt.Errorf("plugin %s is not installed and no plugin registry is configured; run 'devex plugin install %s' first", pluginName, pluginName))
	}
	if err := b.downloader.DownloadValidatedPluginWithContext(ctx, pluginName); err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("download required plugin %s (retry with 'devex plugin install %s'): %w", pluginName, pluginName, err)
	}
	if err := b.manager.DiscoverPluginsWithContext(ctx); err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("rediscover installed plugin %s: %w", pluginName, err)
	}
	plugin, installed := b.manager.ListPluginsWithContext(ctx)[pluginName]
	if !installed {
		return sdk.PluginMetadata{}, fmt.Errorf("plugin %s was downloaded but could not be discovered; run 'devex plugin info %s' to diagnose the installation", pluginName, pluginName)
	}
	return plugin, nil
}

// EnsurePluginVersionWithContext returns an installed plugin at minVersion or
// newer. An older installed plugin is updated from the registry; when that is
// impossible or the registry has nothing new enough, the error names the fix.
// An empty minVersion only ensures the plugin is installed. Installed versions
// that are not semantic versions (local "dev" builds) are accepted as-is.
func (b *PluginBootstrap) EnsurePluginVersionWithContext(ctx context.Context, pluginName, minVersion string) (sdk.PluginMetadata, error) {
	plugin, err := b.EnsurePluginWithContext(ctx, pluginName)
	if err != nil || minVersion == "" {
		return plugin, err
	}
	required, err := semver.NewVersion(minVersion)
	if err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("invalid minimum version %q for plugin %s: %w", minVersion, pluginName, err)
	}
	if pluginSatisfies(plugin, required) {
		return plugin, nil
	}
	installedVersion := plugin.Version
	if viper.GetBool("offline") {
		return sdk.PluginMetadata{}, markPluginError(ErrPluginOutdated, fmt.Errorf("plugin %s %s is older than the required %s and downloads are disabled by --offline; run 'devex plugin update %s' while online, then retry", pluginName, installedVersion, minVersion, pluginName))
	}
	if b.skipDownload || viper.GetBool("skip-plugin-download") || b.downloader == nil {
		return sdk.PluginMetadata{}, markPluginError(ErrPluginOutdated, fmt.Errorf("plugin %s %s is older than the required %s; run 'devex plugin update %s', then retry", pluginName, installedVersion, minVersion, pluginName))
	}
	// Check the registry release first so an update that would not satisfy the
	// requirement never replaces the installed plugin.
	latest, err := b.downloader.FetchPluginMetadata(ctx, pluginName)
	if err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("check registry for plugin %s %s or newer (retry with 'devex plugin update %s'): %w", pluginName, minVersion, pluginName, err)
	}
	if latestVersion, err := semver.NewVersion(latest.Version); err != nil || latestVersion.LessThan(required) {
		return sdk.PluginMetadata{}, fmt.Errorf("plugin %s %s is older than the required %s, and the registry's latest release is %q; upgrade DevEx or use a template that supports this plugin version", pluginName, installedVersion, minVersion, latest.Version)
	}
	log.Info("Updating plugin to meet template requirement", "plugin", pluginName, "installed", installedVersion, "required", minVersion)
	if err := b.downloader.DownloadValidatedPluginWithContext(ctx, pluginName); err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("update plugin %s from %s to at least %s (retry with 'devex plugin update %s'): %w", pluginName, installedVersion, minVersion, pluginName, err)
	}
	if err := b.manager.DiscoverPluginsWithContext(ctx); err != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("rediscover updated plugin %s: %w", pluginName, err)
	}
	plugin, installed := b.manager.ListPluginsWithContext(ctx)[pluginName]
	if !installed {
		return sdk.PluginMetadata{}, fmt.Errorf("plugin %s was updated but could not be discovered; run 'devex plugin info %s' to diagnose the installation", pluginName, pluginName)
	}
	if !pluginSatisfies(plugin, required) {
		return sdk.PluginMetadata{}, fmt.Errorf("plugin %s %s is older than the required %s, and the registry has no newer release; upgrade DevEx or use a template that supports this plugin version", pluginName, plugin.Version, minVersion)
	}
	return plugin, nil
}

// ensurePluginAPIVersion checks that an installed plugin speaks sdk.APIVersion.
// A plugin with a newer api_version is refused immediately (telling the user to
// upgrade devex). A plugin with an older or missing api_version is updated
// through the registry download path when online; if it remains outdated, an
// actionable error is returned. So is a plugin that can't report its version,
// unless it only timed out: a slow plugin is not replaced.
func (b *PluginBootstrap) ensurePluginAPIVersion(ctx context.Context, pluginName string, plugin sdk.PluginMetadata) (sdk.PluginMetadata, error) {
	err := plugin.CheckAPIVersion(pluginName)
	if err == nil {
		return plugin, nil
	}
	var probeErr *sdk.PluginProbeError
	var versionErr *sdk.PluginAPIVersionError
	unreadable := errors.As(err, &probeErr) && !probeErr.TimedOut()
	outdated := errors.As(err, &versionErr) && versionErr.IsOutdated()
	if !unreadable && !outdated {
		return sdk.PluginMetadata{}, err
	}

	return b.refreshOutdatedPlugin(ctx, pluginName, err)
}

// PreparePlugin installs or updates a plugin the way running it would: at
// minVersion or newer (when set) and speaking sdk.APIVersion.
func (b *PluginBootstrap) PreparePlugin(ctx context.Context, pluginName, minVersion string) error {
	plugin, err := b.EnsurePluginVersionWithContext(ctx, pluginName, minVersion)
	if err != nil {
		return err
	}
	_, err = b.ensurePluginAPIVersion(ctx, pluginName, plugin)
	return err
}

// EnsureMaintenancePlugin upgrades older executables that predate catalog
// declarations. The caller must verify the refreshed operation and scope.
func (b *PluginBootstrap) EnsureMaintenancePlugin(ctx context.Context, pluginName string) (sdk.PluginMetadata, error) {
	plugin, err := b.EnsurePluginWithContext(ctx, pluginName)
	if err != nil {
		return sdk.PluginMetadata{}, err
	}
	if plugin, err = b.ensurePluginAPIVersion(ctx, pluginName, plugin); err != nil {
		return sdk.PluginMetadata{}, err
	}
	if plugin.Catalog != nil {
		return plugin, nil
	}
	missing := fmt.Errorf("plugin %s lacks catalog metadata; run 'devex plugin update %s' while online, then retry", pluginName, pluginName)
	updated, err := b.refreshOutdatedPlugin(ctx, pluginName, missing)
	if err != nil {
		return sdk.PluginMetadata{}, err
	}
	if updated.Catalog == nil {
		return sdk.PluginMetadata{}, missing
	}
	return updated, nil
}

// olderPluginLock keeps concurrent installs from updating the same plugin
// twice. A channel lets a cancelled install stop waiting for it.
var olderPluginLock = make(chan struct{}, 1)

// UpdatePluginForItems replaces the installed plugin at version, which rejects
// an item of req, when the registry has a newer release. It reports whether
// another version is installed now. A failed update is logged and leaves the
// installed plugin; an error means req must not run. Organization policy was
// checked with the old plugin's schema, so the items are checked again with
// the new one.
func (b *PluginBootstrap) UpdatePluginForItems(ctx context.Context, pluginName, version string, req sdk.Request) (bool, error) {
	if err := ValidatePluginName(pluginName); err != nil {
		return false, fmt.Errorf("invalid plugin name: %w", err)
	}
	if err := b.checkOrgPolicy(pluginName); err != nil {
		return false, err
	}
	select {
	case olderPluginLock <- struct{}{}:
		defer func() { <-olderPluginLock }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	updated, err := b.updateOlderPlugin(ctx, pluginName, version)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		log.Warn("Could not update outdated plugin", "plugin", pluginName, "error", err)
		return false, nil
	}
	if !updated {
		return false, nil
	}
	security.SetSchemaLoader(b.Schemas())
	return true, b.checkOrgPolicyItems(ctx, pluginName, req)
}

// updateOlderPlugin keeps a local build without a semantic version, as
// EnsurePluginVersionWithContext does, and a plugin whose newer release needs
// a newer DevEx.
func (b *PluginBootstrap) updateOlderPlugin(ctx context.Context, pluginName, version string) (bool, error) {
	plugin, installed := b.InstalledPlugins(ctx)[pluginName]
	if installed && plugin.Version != version {
		return true, nil
	}
	if !installed || viper.GetBool("offline") || b.skipDownload || viper.GetBool("skip-plugin-download") || b.downloader == nil {
		return false, nil
	}
	latest, err := b.downloader.FetchPluginMetadata(ctx, pluginName)
	if err != nil {
		return false, fmt.Errorf("check registry for plugin %s: %w", pluginName, err)
	}
	if PluginSatisfies(plugin, latest.Version) {
		return false, nil
	}
	if latest.APIVersion != 0 {
		if err := sdk.CheckAPIVersion(pluginName, latest.APIVersion); err != nil {
			return false, err
		}
	}
	outdated := fmt.Errorf("plugin %s %s is older than the registry's %s", pluginName, plugin.Version, latest.Version)
	current, err := b.refreshOutdatedPlugin(ctx, pluginName, outdated)
	if err != nil {
		return false, err
	}
	// The caller checks its items again after an update, so a download that
	// is still the same version must not count as one.
	return current.Version != version, nil
}

func (b *PluginBootstrap) refreshOutdatedPlugin(ctx context.Context, pluginName string, err error) (sdk.PluginMetadata, error) {
	if viper.GetBool("offline") || b.skipDownload || viper.GetBool("skip-plugin-download") || b.downloader == nil {
		return sdk.PluginMetadata{}, err
	}

	log.Info("Updating outdated plugin", "plugin", pluginName, "reason", err)
	if downloadErr := b.downloader.DownloadValidatedPluginWithContext(ctx, pluginName); downloadErr != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("%w: automatic update failed: %w", err, downloadErr)
	}
	if discoverErr := b.manager.DiscoverPluginsWithContext(ctx); discoverErr != nil {
		return sdk.PluginMetadata{}, fmt.Errorf("rediscover updated plugin %s: %w", pluginName, discoverErr)
	}
	updated, installed := b.manager.ListPluginsWithContext(ctx)[pluginName]
	if !installed {
		return sdk.PluginMetadata{}, fmt.Errorf("plugin %s was updated but could not be discovered; run 'devex plugin info %s' to diagnose the installation", pluginName, pluginName)
	}
	if checkErr := updated.CheckAPIVersion(pluginName); checkErr != nil {
		return sdk.PluginMetadata{}, checkErr
	}
	b.refreshProviders(ctx)
	return updated, nil
}

// Environment returns the detected host environment formatted for v2 plugin requests.
func (b *PluginBootstrap) Environment() sdk.Environment {
	if b != nil && b.platform != nil {
		return sdk.Environment{
			OS:           b.platform.OS,
			Distribution: b.platform.Distribution,
			Version:      b.platform.Version,
			Arch:         b.platform.Architecture,
			Desktop:      b.platform.DesktopEnv,
		}
	}
	return sdk.Environment{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}
}

// PluginSatisfies reports whether an installed plugin meets minVersion, by the
// same rule EnsurePluginVersionWithContext uses.
func PluginSatisfies(plugin sdk.PluginMetadata, minVersion string) bool {
	required, err := semver.NewVersion(minVersion)
	return err == nil && pluginSatisfies(plugin, required)
}

func pluginSatisfies(plugin sdk.PluginMetadata, required *semver.Version) bool {
	installed, err := semver.NewVersion(plugin.Version)
	if err != nil {
		return true
	}
	return !installed.LessThan(required)
}

// IsPluginAvailable checks if a plugin is available for installation
func (b *PluginBootstrap) IsPluginAvailable(ctx context.Context, pluginName string) bool {
	if err := ValidatePluginName(pluginName); err != nil {
		log.Warn("Invalid plugin name provided", "name", pluginName, "error", err)
		return false
	}

	// An installed plugin is usable without asking the registry, including offline.
	pluginBase := "devex-plugin-" + pluginName
	if runtime.GOOS == "windows" {
		pluginBase += ".exe"
	}
	if info, err := os.Stat(filepath.Join(b.manager.GetPluginDir(), pluginBase)); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0) {
		return true
	}

	plugins, err := b.downloader.GetAvailablePlugins(ctx)
	if err != nil {
		return false
	}
	_, exists := plugins[pluginName]
	return exists
}

func (b *PluginBootstrap) recordDownloadErrors(err error) {
	if b.downloadErrors == nil {
		b.downloadErrors = make(map[string]error)
	}
	var multiErr *sdk.MultiError
	if errors.As(err, &multiErr) {
		for _, downloadErr := range multiErr.Errors {
			b.recordDownloadErrors(downloadErr)
		}
		return
	}
	var downloadErr *sdk.DownloadError
	if errors.As(err, &downloadErr) {
		b.downloadErrors[downloadErr.Plugin] = downloadErr
	}
}

// PluginDownloadError returns the bootstrap download failure for a plugin, if any.
func (b *PluginBootstrap) PluginDownloadError(pluginName string) error {
	return b.downloadErrors[pluginName]
}

func (b *PluginBootstrap) checkOrgPolicy(pluginName string) error {
	return security.PluginFilter(b.homeDir)(pluginName)
}

// SetPluginSettings installs the `plugins:` section of the user's
// configuration, keyed by plugin name. Every later request carries its
// plugin's block.
func (b *PluginBootstrap) SetPluginSettings(settings map[string]map[string]any) {
	b.pluginSettings = settings
}

// PluginSettings returns the effective provider-forwarded settings block for
// pluginName from the user's configuration (nil when disabled or unconfigured).
func (b *PluginBootstrap) PluginSettings(pluginName string) map[string]any {
	if b == nil {
		return nil
	}
	block := b.pluginSettings[pluginName]
	if pluginschema.Disabled(block) {
		return nil
	}
	return pluginschema.ProviderSettings(block)
}

// InstalledPlugins lists the plugins installed on this machine.
func (b *PluginBootstrap) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	if b == nil || b.manager == nil {
		return nil
	}
	return b.manager.ListPluginsWithContext(ctx)
}

// Schemas reads and caches the config schemas plugins own.
func (b *PluginBootstrap) Schemas() *pluginschema.Store {
	if b == nil {
		return nil
	}
	if b.schemas == nil {
		b.schemas = pluginschema.NewStore(b.homeDir, b)
	}
	return b.schemas
}

// redactingContext builds the execution context and redactor for one plugin
// request: sensitive values already carried on ctx (such as template answers)
// plus any values in req.Settings and req.Items the plugin's schema marks
// x-devex-secret. The values stay on ctx and never enter req.
func (b *PluginBootstrap) redactingContext(ctx context.Context, pluginName string, req sdk.Request) (context.Context, *redact.Redactor) {
	values := redact.ValuesFrom(ctx)
	if req.Command != sdk.CommandSchema {
		values = append(values, b.Schemas().SecretValues(ctx, pluginName, req.Settings, req.Items)...)
	}
	if len(values) == 0 {
		return ctx, nil
	}
	r := redact.New(values)
	return sdk.WithOutputRedactor(ctx, r), r
}

func redactDescription(desc *sdk.Description, r *redact.Redactor) {
	for i := range desc.Args {
		desc.Args[i] = r.Redact(desc.Args[i])
	}
	for i := range desc.Actions {
		desc.Actions[i].Target = r.Redact(desc.Actions[i].Target)
		desc.Actions[i].Detail = r.Redact(desc.Actions[i].Detail)
	}
	for i := range desc.Downloads {
		desc.Downloads[i].URL = r.Redact(desc.Downloads[i].URL)
		desc.Downloads[i].Verification.ChecksumURL = r.Redact(desc.Downloads[i].Verification.ChecksumURL)
		desc.Downloads[i].Verification.SHA256 = r.Redact(desc.Downloads[i].Verification.SHA256)
		desc.Downloads[i].Verification.Fingerprint = r.Redact(desc.Downloads[i].Verification.Fingerprint)
	}
	for i := range desc.Notes {
		desc.Notes[i] = r.Redact(desc.Notes[i])
	}
}

// CheckEnabled refuses a plugin the configuration disabled.
func (b *PluginBootstrap) CheckEnabled(pluginName string) error {
	if pluginschema.Disabled(b.pluginSettings[pluginName]) {
		return fmt.Errorf("plugin %s is disabled: remove `enabled: false` from plugins.%s in your configuration to use it", pluginName, pluginName)
	}
	return nil
}

// applyPluginSettings merges the user's `plugins.<name>` block into a request
// and refuses a plugin the configuration disabled. Settings already on the
// request win, so a flag typed on a command line overrides a configured value.
// Configured values for the settings named in overridden are left out.
func (b *PluginBootstrap) applyPluginSettings(pluginName string, req *sdk.Request, overridden ...string) error {
	if req.Command == sdk.CommandSchema {
		// A disabled plugin still describes its configuration, so the block
		// that disabled it can be validated.
		return nil
	}
	if err := b.CheckEnabled(pluginName); err != nil {
		return err
	}
	configured := pluginschema.ProviderSettings(b.pluginSettings[pluginName])
	for _, key := range overridden {
		delete(configured, key)
	}
	if len(configured) == 0 {
		// A flag may still name a setting the CLI consumes; no provider
		// receives one, so it is dropped here too.
		return pluginschema.DropCLIOwned(req)
	}
	// Merge as encoded JSON so a request value reaches the plugin exactly as
	// it arrived, without a round trip through float64.
	merged := make(map[string]json.RawMessage, len(configured))
	for key, value := range configured {
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode configured setting %s for plugin %s: %w", key, pluginName, err)
		}
		merged[key] = encoded
	}
	if len(req.Settings) > 0 && string(req.Settings) != "null" {
		var fromRequest map[string]json.RawMessage
		if err := json.Unmarshal(req.Settings, &fromRequest); err != nil {
			// The request carries settings of a shape this plugin defines
			// itself; configured keys cannot be merged into it.
			return nil //nolint:nilerr // the plugin reads these settings itself
		}
		for key, value := range fromRequest {
			// The plugin's decoder matches a field name without regard to
			// case, so a configured `apitoken` and a typed `--apiToken` are
			// the same setting: the typed one must replace it, not join it.
			for configured := range merged {
				if configured != key && strings.EqualFold(configured, key) {
					delete(merged, configured)
				}
			}
			merged[key] = value
		}
	}
	for key := range merged {
		if pluginschema.CLIOwned(key) {
			delete(merged, key)
		}
	}
	raw, err := sdk.MarshalSettings(merged)
	if err != nil {
		return err
	}
	req.Settings = raw
	return nil
}

// checkOrgPolicySettings enforces organization source policy against the
// settings sent to a plugin: every value the plugin's settings schema marks
// x-devex-source. It runs once the plugin is installed, so its schema can be
// read; settings whose schema cannot be read are refused under source rules.
func (b *PluginBootstrap) checkOrgPolicySettings(ctx context.Context, pluginName string, raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	policy, err := security.LoadOrgPolicyCached(b.homeDir)
	if err != nil {
		return err
	}
	return policy.CheckPluginSettings(ctx, pluginName, raw)
}

// checkOrgPolicyItems enforces organization source policy against the operands
// of a manual run, unless it removes or looks up what it names. Every other request comes from an application or a template
// step, whose items policy checked before the run started.
func (b *PluginBootstrap) checkOrgPolicyItems(ctx context.Context, pluginName string, req sdk.Request) error {
	policy, err := security.LoadOrgPolicyCached(b.homeDir)
	if err != nil {
		return err
	}
	command := req.Command
	if req.TargetCommand != "" {
		command = req.TargetCommand
	}
	if security.RemovesOrQueries(command) {
		return nil
	}
	return policy.CheckPluginItems(ctx, pluginName, command, req.Items)
}

// checkOrgPolicyDownloads enforces organization source policy against the URLs
// built into the plugin that it would fetch for this request. It runs right
// before the request, when the machine is in the state the plugin will find.
func (b *PluginBootstrap) checkOrgPolicyDownloads(ctx context.Context, pluginName string, req sdk.Request, opts sdk.PluginRunOptions) error {
	policy, err := security.LoadOrgPolicyCached(b.homeDir)
	if err != nil {
		return err
	}
	return policy.CheckRequestDownloads(ctx, b.Schemas(), pluginName, req, opts)
}

// DescribePlugin asks an installed plugin what req would change, without
// running it. Unlike RunPlugin it never downloads the plugin: a plugin that
// is not installed yet cannot be previewed.
func (b *PluginBootstrap) DescribePlugin(ctx context.Context, pluginName string, req sdk.Request) (sdk.Description, error) {
	return b.DescribePluginWithOptions(ctx, pluginName, req, sdk.PluginRunOptions{})
}

// DescribePluginWithOptions is DescribePlugin with the environment and
// directory the request would run with.
func (b *PluginBootstrap) DescribePluginWithOptions(ctx context.Context, pluginName string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Description, error) {
	if err := ValidatePluginName(pluginName); err != nil {
		return sdk.Description{}, fmt.Errorf("invalid plugin name: %w", err)
	}
	if err := b.checkOrgPolicy(pluginName); err != nil {
		return sdk.Description{}, err
	}
	if req.Environment == (sdk.Environment{}) {
		req.Environment = b.Environment()
	}
	if err := b.applyPluginSettings(pluginName, &req); err != nil {
		return sdk.Description{}, err
	}
	if err := b.checkOrgPolicySettings(ctx, pluginName, req.Settings); err != nil {
		return sdk.Description{}, err
	}
	ctx, redactor := b.redactingContext(ctx, pluginName, req)
	desc, err := b.manager.DescribePluginWithOptions(ctx, pluginName, req, opts)
	if err != nil {
		// The SDK checks the description after the output was redacted, and its
		// errors quote it.
		return sdk.Description{}, redactor.Error(err)
	}
	redactDescription(&desc, redactor)
	return desc, nil
}

// markUnattended tells the plugin process and its request not to prompt when
// nobody can answer.
func markUnattended(ctx context.Context, req *sdk.Request) context.Context {
	if interaction.IsInteractiveMode() && !sdk.IsUnattended(ctx) {
		return ctx
	}
	req.Options.Unattended = true
	return sdk.WithUnattended(ctx)
}

// RunPlugin executes a v2 plugin request using standard terminal streams.
func (b *PluginBootstrap) RunPlugin(ctx context.Context, pluginName string, req sdk.Request) (sdk.Response, error) {
	return b.RunPluginWithIO(ctx, pluginName, req, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
}

// RunPluginWithIO executes a v2 plugin request with caller-owned streams.
func (b *PluginBootstrap) RunPluginWithIO(ctx context.Context, pluginName string, req sdk.Request, streams sdk.OperationIO) (sdk.Response, error) {
	return b.RunPluginWithOptions(ctx, pluginName, req, sdk.PluginRunOptions{IO: streams})
}

// RunPluginWithOptions executes a v2 plugin request with caller-owned streams,
// environment overrides, and working directory.
func (b *PluginBootstrap) RunPluginWithOptions(ctx context.Context, pluginName string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	// Download providers fetch through the SDK artifact cache, which honours
	// the root --offline and --no-cache flags on every request.
	req.Options.Offline = req.Options.Offline || viper.GetBool("offline")
	req.Options.NoCache = req.Options.NoCache || viper.GetBool("no-cache")
	ctx = markUnattended(ctx, &req)
	if err := ValidatePluginName(pluginName); err != nil {
		return sdk.Response{}, fmt.Errorf("invalid plugin name: %w", err)
	}
	if err := b.checkOrgPolicy(pluginName); err != nil {
		return sdk.Response{}, err
	}
	if req.APIVersion == 0 {
		req.APIVersion = sdk.APIVersion
	}
	if req.Environment == (sdk.Environment{}) {
		req.Environment = b.Environment()
	}
	if err := b.applyPluginSettings(pluginName, &req); err != nil {
		return sdk.Response{}, err
	}

	plugin, installed := b.manager.ListPluginsWithContext(ctx)[pluginName]
	if !installed {
		if err := b.PluginDownloadError(pluginName); err != nil {
			return sdk.Response{}, fmt.Errorf("required plugin %s is unavailable: %w", pluginName, err)
		}
		// Steps can need plugins the startup bootstrap didn't fetch; download
		// and verify them now unless --offline or --skip-plugin-download is set.
		var err error
		plugin, err = b.EnsurePluginWithContext(ctx, pluginName)
		if err != nil {
			return sdk.Response{}, err
		}
	}
	if _, err := b.ensurePluginAPIVersion(ctx, pluginName, plugin); err != nil {
		return sdk.Response{}, err
	}
	if err := b.checkOrgPolicySettings(ctx, pluginName, req.Settings); err != nil {
		return sdk.Response{}, err
	}
	if err := b.checkOrgPolicyDownloads(ctx, pluginName, req, opts); err != nil {
		return sdk.Response{}, err
	}
	ctx, _ = b.redactingContext(ctx, pluginName, req)

	manager, eligible := installretry.Eligible(pluginName, req)
	if !eligible {
		return b.manager.Run(ctx, pluginName, req, opts)
	}
	policy, err := installretry.Configured()
	if err != nil {
		return sdk.Response{}, err
	}
	var lastResp sdk.Response
	err = policy.Run(ctx, manager, opts.IO.Stderr, func(stderr io.Writer) error {
		attemptOpts := opts
		attemptOpts.IO.Stderr = stderr
		var runErr error
		lastResp, runErr = b.manager.Run(ctx, pluginName, req, attemptOpts)
		return runErr
	})
	return lastResp, err
}

// RunInstalledPlugin runs an already installed plugin without downloading or
// updating it, for previews shown before the user accepts a plan. A plugin
// built for another protocol version is refused, not replaced.
func (b *PluginBootstrap) RunInstalledPlugin(ctx context.Context, pluginName string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	ctx = markUnattended(ctx, &req)
	if err := ValidatePluginName(pluginName); err != nil {
		return sdk.Response{}, fmt.Errorf("invalid plugin name: %w", err)
	}
	if err := b.checkOrgPolicy(pluginName); err != nil {
		return sdk.Response{}, err
	}
	plugin, installed := b.manager.ListPluginsWithContext(ctx)[pluginName]
	if !installed {
		return sdk.Response{}, fmt.Errorf("plugin %s is not installed", pluginName)
	}
	if err := plugin.CheckAPIVersion(pluginName); err != nil {
		return sdk.Response{}, err
	}
	if req.APIVersion == 0 {
		req.APIVersion = sdk.APIVersion
	}
	if req.Environment == (sdk.Environment{}) {
		req.Environment = b.Environment()
	}
	if err := b.applyPluginSettings(pluginName, &req); err != nil {
		return sdk.Response{}, err
	}
	if err := b.checkOrgPolicySettings(ctx, pluginName, req.Settings); err != nil {
		return sdk.Response{}, err
	}
	ctx, _ = b.redactingContext(ctx, pluginName, req)
	return b.manager.Run(ctx, pluginName, req, opts)
}

// GetPlatform returns the detected platform
func (b *PluginBootstrap) GetPlatform() *platform.Platform {
	return b.platform
}

// SetSilent enables/disables silent mode for plugin downloading
func (b *PluginBootstrap) SetSilent(silent bool) {
	if b.downloader != nil {
		b.downloader.SetSilent(silent)
	}
}

// NewPluginManagementCmdWithSettings returns the plugin command with the
// `plugins:` section of the user's configuration, so a plugin run carries the
// settings every other request carries.
func NewPluginManagementCmdWithSettings(settings map[string]map[string]any) *cobra.Command {
	return (&PluginBootstrap{pluginSettings: settings}).createPluginManagementCmd()
}

func (b *PluginBootstrap) createPluginManagementCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "plugin", Short: "Install, inspect, run, update, and remove DevEx plugins",
		Example: "  devex plugin list --format json\n  devex plugin install tool-stackdetector\n  devex plugin run tool-stackdetector detect --path=.\n  devex plugin update --all",
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// Cobra cannot short-circuit help for run, which parses its own
			// flags, so skip config and plugin setup when run help is requested.
			if cmd.DisableFlagParsing {
				if _, err := parsePluginRunFlags(cmd, args); errors.Is(err, pflag.ErrHelp) {
					return nil
				}
			}
			// Preserve the root's configuration setup when overriding its hook.
			if root := cmd.Root(); root.Name() != "plugin" && root.PersistentPreRunE != nil {
				if err := root.PersistentPreRunE(cmd, args); err != nil {
					return err
				}
			}
			if b.manager == nil {
				initialized, err := NewPluginBootstrap(true)
				if err != nil {
					return err
				}
				configured := b.pluginSettings
				*b = *initialized
				b.pluginSettings = configured
				// The schema store holds the bootstrap it reads plugins
				// through, so rebind it to this one after the copy.
				b.schemas = pluginschema.NewStore(b.homeDir, b)
			}
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			if err := b.manager.DiscoverPluginsWithContext(cmd.Context()); err != nil {
				return err
			}
			return cmd.Context().Err()
		},
	}
	list := &cobra.Command{Use: "list", Short: "List installed versions, paths, and registry updates", Args: cobra.NoArgs, RunE: b.handleListPlugins}
	list.Flags().String("format", "table", "Output format (table, json)")
	search := &cobra.Command{Use: "search [query]", Short: "Search the plugin registry", Args: cobra.MaximumNArgs(1), RunE: b.handleSearchPlugins}
	install := &cobra.Command{Use: "install <name>", Short: "Install a checksum-verified plugin", Args: pluginNamesArgs(1), RunE: b.handleInstallPlugin}
	remove := &cobra.Command{Use: "remove <name>", Short: "Remove an installed plugin and its install record", Args: pluginNamesArgs(1), RunE: b.handleRemovePlugin}
	remove.Flags().Bool("force", false, "Allow removal of critical package-manager and system-setup plugins")
	update := &cobra.Command{Use: "update [name...]", Short: "Update named plugins or every installed plugin with --all", Args: func(cmd *cobra.Command, args []string) error {
		all, _ := cmd.Flags().GetBool("all")
		if (len(args) == 0) == !all {
			return fmt.Errorf("specify plugin names or --all, for example: devex plugin update --all")
		}
		return pluginNamesArgs(-1)(cmd, args)
	}, RunE: b.handleUpdatePlugins}
	update.Flags().Bool("all", false, "Update all installed plugins")
	info := &cobra.Command{Use: "info <name>", Short: "Show installed plugin metadata and commands", Args: pluginNamesArgs(1), RunE: b.handlePluginInfo}
	run := &cobra.Command{Use: "run <name> <command> [args...]", Short: "Run an installed plugin command (flags are passed through)", DisableFlagParsing: true, Args: func(cmd *cobra.Command, args []string) error {
		// Cobra validates args before running hooks, so global flags given
		// before the plugin name are applied here, ahead of config setup.
		remaining, err := parsePluginRunFlags(cmd, args)
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := cobra.MinimumNArgs(2)(cmd, remaining); err != nil {
			return err
		}
		return ValidatePluginName(remaining[0])
	}, RunE: func(cmd *cobra.Command, args []string) error {
		remaining, err := parsePluginRunFlags(cmd, args)
		if errors.Is(err, pflag.ErrHelp) {
			return cmd.Help()
		}
		if err != nil {
			return err
		}
		return b.handleRunPlugin(cmd, remaining)
	}}
	registry := &cobra.Command{Use: "registry", Short: "Show plugin registry configuration", Args: cobra.NoArgs, RunE: b.handleRegistryInfo}
	schema := &cobra.Command{
		Use:   "schema <name>",
		Short: "Show the config schema a plugin owns",
		Long: `Show the JSON Schema a plugin owns for its own configuration.

The schema has two sections. "item" is the provider section a catalog install
option may carry, and "settings" is the block allowed under plugins.<name> in
your configuration. Fields marked x-devex-source name something the plugin
will trust; fields marked x-devex-secret are never printed by DevEx.`,
		Example: "  devex plugin schema package-manager-brew",
		Args:    pluginNamesArgs(1),
		RunE:    b.handlePluginSchema,
	}
	cmd.AddCommand(list, search, install, remove, update, info, run, registry, schema)
	return cmd
}

// handlePluginSchema prints the config schema a plugin owns, read from the
// plugin itself and cached by plugin name, version and checksum.
func (b *PluginBootstrap) handlePluginSchema(cmd *cobra.Command, args []string) error {
	if err := b.checkOrgPolicy(args[0]); err != nil {
		return err
	}
	doc, err := b.Schemas().Load(cmd.Context(), args[0])
	if err != nil {
		return err
	}
	// Print the schema document itself, so a generic JSON Schema tool applies
	// the provider's constraints, with the plugin's identity alongside it.
	sections := map[string]any{}
	if doc.Item != nil {
		sections["item"] = doc.Item
	}
	if doc.Settings != nil {
		sections["settings"] = doc.Settings
	}
	output, err := json.MarshalIndent(map[string]any{
		"$schema":              sdk.SchemaDialect,
		"title":                doc.Plugin,
		"version":              doc.Version,
		"type":                 "object",
		"additionalProperties": false,
		"properties":           sections,
		"plugin":               doc.Plugin,
		"checksum":             doc.Checksum,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal plugin schema: %w", err)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(output))
	return err
}

// parsePluginRunFlags applies global flags that precede the plugin name and
// returns the rest unparsed, so plugin flags pass through unchanged.
// printPluginCommandHelp prints a plugin command's description and flags from
// its manifest. Flag values go inline: --name=value.
func printPluginCommandHelp(w io.Writer, plugin, command string, commands []sdk.PluginCommand) {
	_, _ = fmt.Fprintf(w, "devex plugin run %s %s [items...] [--flag=value...] [-- command...]\n", plugin, command)
	for _, c := range commands {
		if c.Name != command {
			continue
		}
		if c.Description != "" {
			_, _ = fmt.Fprintf(w, "\n%s\n", c.Description)
		}
		if c.Usage != "" && c.Usage != c.Description {
			_, _ = fmt.Fprintf(w, "%s\n", c.Usage)
		}
		if len(c.Flags) > 0 {
			_, _ = fmt.Fprintln(w, "\nFlags:")
			names := slices.Sorted(maps.Keys(c.Flags))
			for _, name := range names {
				_, _ = fmt.Fprintf(w, "  --%s=VALUE  %s\n", name, c.Flags[name])
			}
		}
	}
}

func parsePluginRunFlags(cmd *cobra.Command, args []string) ([]string, error) {
	flags := pflag.NewFlagSet("plugin-run", pflag.ContinueOnError)
	flags.SetInterspersed(false)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	flags.AddFlagSet(cmd.Root().PersistentFlags())
	flags.AddFlagSet(cmd.InheritedFlags())
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	return flags.Args(), nil
}

// PluginRunDryRun reads a --dry-run typed after the plugin's command, where
// "plugin run" leaves the flags to the plugin. args are the arguments of cmd,
// and set is false without that flag.
func PluginRunDryRun(cmd *cobra.Command, args []string) (value, set bool) {
	remaining, err := parsePluginRunFlags(cmd, args)
	if err != nil {
		return false, false
	}
	return typedDryRun(remaining)
}

// typedDryRun is PluginRunDryRun for the plugin name, its command and its
// arguments. A value that is not a boolean counts as a dry run, because the
// plugin refuses to run with it.
func typedDryRun(args []string) (value, set bool) {
	if len(args) < 2 {
		return false, false
	}
	operands := args[2:]
	if end := slices.Index(operands, "--"); end >= 0 {
		operands = operands[:end]
	}
	settings, _, _ := sdk.ParseFlagArgs(operands)
	typed, set := settings["dry_run"]
	if !set {
		return false, false
	}
	value, err := strconv.ParseBool(fmt.Sprint(typed))
	return value || err != nil, true
}

func pluginNamesArgs(count int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if count >= 0 {
			if err := cobra.ExactArgs(count)(cmd, args); err != nil {
				return err
			}
		}
		for _, name := range args {
			if err := ValidatePluginName(name); err != nil {
				return err
			}
		}
		return nil
	}
}

type installedPlugin struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	Path            string `json:"path"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
}

func (b *PluginBootstrap) handleListPlugins(cmd *cobra.Command, args []string) error {
	format, _ := cmd.Flags().GetString("format")
	if format != "table" && format != "json" {
		return fmt.Errorf("invalid format %q: use table or json", format)
	}
	installed := b.manager.ListPluginsWithContext(cmd.Context())
	latest := map[string]sdk.PluginMetadata{}
	if !viper.GetBool("offline") && len(installed) > 0 {
		var err error
		latest, err = b.downloader.GetAvailablePlugins(cmd.Context())
		if err != nil {
			if cmd.Context().Err() != nil {
				return cmd.Context().Err()
			}
			cmd.PrintErrf("Warning: latest registry versions unavailable: %v\n", err)
		}
	}
	rows := make([]installedPlugin, 0, len(installed))
	for _, name := range sortedPluginNames(installed) {
		metadata := installed[name]
		row := installedPlugin{Name: name, Version: metadata.Version, Path: metadata.Path, LatestVersion: "unknown"}
		if remote, ok := latest[name]; ok {
			row.LatestVersion = remote.Version
			localVersion, localErr := semver.NewVersion(metadata.Version)
			remoteVersion, remoteErr := semver.NewVersion(remote.Version)
			row.UpdateAvailable = localErr == nil && remoteErr == nil && remoteVersion.GreaterThan(localVersion)
		}
		rows = append(rows, row)
	}
	if format == "json" {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(rows)
	}
	if len(rows) == 0 {
		cmd.Println("No plugins installed. Run 'devex plugin search' to find plugins.")
		return nil
	}
	writer := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(writer, "NAME\tVERSION\tLATEST\tSTATUS\tPATH")
	for _, row := range rows {
		status := ""
		if row.UpdateAvailable {
			status = "update available"
		}
		_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", row.Name, row.Version, row.LatestVersion, status, row.Path)
	}
	return writer.Flush()
}

func sortedPluginNames(plugins map[string]sdk.PluginMetadata) []string {
	names := make([]string, 0, len(plugins))
	for name := range plugins {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func requirePluginNetwork() error {
	if viper.GetBool("offline") {
		return fmt.Errorf("registry access is disabled by --offline; retry without offline mode")
	}
	return nil
}

func (b *PluginBootstrap) handleSearchPlugins(cmd *cobra.Command, args []string) error {
	if err := requirePluginNetwork(); err != nil {
		return err
	}
	query := ""
	if len(args) > 0 {
		query = args[0]
	}
	results, err := b.downloader.SearchPlugins(cmd.Context(), query)
	if err != nil {
		return fmt.Errorf("search plugin registry (check DEVEX_PLUGIN_REGISTRY_URL and your connection): %w", err)
	}
	if len(results) == 0 {
		cmd.Printf("No plugins found for query: %s\n", query)
	}
	for _, name := range sortedPluginNames(results) {
		metadata := results[name]
		key := fmt.Sprintf("%s-%s", runtime.GOOS, runtime.GOARCH)
		_, supported := metadata.Binaries[key]
		cmd.Printf("%s %s — %s (available for %s: %t)\n", name, metadata.Version, metadata.Description, key, supported)
	}
	return nil
}

func (b *PluginBootstrap) handleInstallPlugin(cmd *cobra.Command, args []string) error {
	if err := b.checkOrgPolicy(args[0]); err != nil {
		return err
	}
	if err := requirePluginNetwork(); err != nil {
		return err
	}
	if viper.GetBool("dry-run") {
		version, checksum, err := b.previewPluginDownload(cmd, args[0])
		if err != nil {
			return fmt.Errorf("preview install plugin %s: %w", args[0], err)
		}
		path := filepath.Join(b.manager.GetPluginDir(), sdk.PluginExecutableName(args[0], runtime.GOOS))
		cmd.Printf("Would install %s %s\nChecksum: %s\nPath: %s\n", args[0], version, checksum, path)
		return nil
	}
	if err := b.downloader.DownloadValidatedPluginWithContext(cmd.Context(), args[0]); err != nil {
		return fmt.Errorf("install plugin %s: %w", args[0], err)
	}
	if err := b.manager.DiscoverPluginsWithContext(cmd.Context()); err != nil {
		return err
	}
	cmd.Printf("Plugin %s installed successfully. Run 'devex plugin info %s' for commands.\n", args[0], args[0])
	return nil
}

// previewPluginDownload returns the version and checksum a download would
// install for this platform, without downloading.
func (b *PluginBootstrap) previewPluginDownload(cmd *cobra.Command, name string) (string, string, error) {
	metadata, err := b.downloader.FetchPluginMetadata(cmd.Context(), name)
	if err != nil {
		return "", "", err
	}
	platformKey := runtime.GOOS + "-" + runtime.GOARCH
	binary, ok := metadata.Binaries[platformKey]
	if !ok {
		return "", "", fmt.Errorf("plugin %s not available for platform %s", name, platformKey)
	}
	return metadata.Version, binary.Checksum, nil
}

func (b *PluginBootstrap) installed(cmd *cobra.Command, name string) (sdk.PluginMetadata, error) {
	ctx := cmd.Context()
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	metadata, ok := b.manager.ListPluginsWithContext(ctx)[name]
	if !ok {
		return metadata, fmt.Errorf("plugin %s is not installed; run 'devex plugin install %s'", name, name)
	}
	return metadata, nil
}

func (b *PluginBootstrap) handleRunPlugin(cmd *cobra.Command, args []string) error {
	if err := b.checkOrgPolicy(args[0]); err != nil {
		return err
	}
	metadata, err := b.installed(cmd, args[0])
	if err != nil {
		return err
	}
	typedValue, typed := typedDryRun(args)
	dryRun := typedValue || viper.GetBool("dry-run") && (!typed || cmd.Root().PersistentFlags().Changed("dry-run"))
	// An older plugin is updated first, so its commands are the current ones. A
	// dry run must not replace it.
	if err := metadata.CheckAPIVersion(args[0]); err != nil && dryRun {
		return fmt.Errorf("a dry run can't update the plugin, run 'devex plugin update %s' first: %w", args[0], err)
	}
	if metadata, err = b.ensurePluginAPIVersion(cmd.Context(), args[0], metadata); err != nil {
		return err
	}
	// The SDK answers schema and describe for every provider, declared or not.
	standard := args[1] == sdk.CommandSchema || args[1] == sdk.CommandDescribe
	if !standard && !slices.Contains(getCommandNames(metadata.Commands), args[1]) {
		return fmt.Errorf("unknown command %q for plugin %s; run 'devex plugin info %s' for available commands", args[1], args[0], args[0])
	}
	// --help before -- shows the command's help and never runs it.
	operandArgs := args[2:]
	if i := slices.Index(operandArgs, "--"); i >= 0 {
		operandArgs = operandArgs[:i]
	}
	if slices.Contains(operandArgs, "--help") || slices.Contains(operandArgs, "-h") {
		printPluginCommandHelp(cmd.OutOrStdout(), args[0], args[1], metadata.Commands)
		return nil
	}
	ctx := cmd.Context()
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	// describe names the command it previews first: describe install git.
	operands, target := args[2:], ""
	if args[1] == sdk.CommandDescribe && len(operands) > 0 && !strings.HasPrefix(operands[0], "-") {
		target, operands = operands[0], operands[1:]
	}
	req, err := sdk.RequestFromArgs(args[1], operands)
	if err != nil {
		return err
	}
	req.TargetCommand = target
	req.Environment = b.Environment()
	req.Options.Unattended = !interaction.IsInteractiveMode()
	// A manual run carries the same configured settings as any other request,
	// with the flags typed here winning over them.
	var typedKeys []string
	if typed {
		// RequestFromArgs moved it from the settings to the request options.
		typedKeys = []string{"dry_run"}
	}
	if err := b.applyPluginSettings(args[0], &req, typedKeys...); err != nil {
		return err
	}
	if err := b.checkOrgPolicySettings(ctx, args[0], req.Settings); err != nil {
		return err
	}
	if err := b.checkOrgPolicyItems(ctx, args[0], req); err != nil {
		return err
	}
	if err := b.checkOrgPolicyDownloads(ctx, args[0], req, sdk.PluginRunOptions{}); err != nil {
		return err
	}
	ctx, redactor := b.redactingContext(ctx, args[0], req)
	opts := sdk.PluginRunOptions{IO: sdk.OperationIO{Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr()}}
	if dryRun {
		req.Options.DryRun = true
	}
	// Always set it, or the plugin inherits a value that a flag overruled.
	opts.Env = []string{fmt.Sprintf("DEVEX_DRY_RUN=%t", req.Options.DryRun)}
	resp, err := b.manager.Run(ctx, args[0], req, opts)
	if err != nil {
		if req.Command == sdk.CommandDescribe && (errors.Is(err, sdk.ErrDescribeUnsupported) || sdk.ExitStatus(err) == sdk.DescribeUnsupportedExitCode) {
			if req.TargetCommand != "" {
				return fmt.Errorf("plugin %s (%s) does not support 'describe %s'; if a newer version adds it, run 'devex plugin update %s': %w", args[0], metadata.Version, req.TargetCommand, args[0], err)
			}
			return fmt.Errorf("plugin %s (%s) does not support 'describe'; if a newer version adds it, run 'devex plugin update %s': %w", args[0], metadata.Version, args[0], err)
		}
		return err
	}
	// is-installed exits nonzero when something is missing, so shell
	// conditionals keep working.
	if req.Command == sdk.CommandIsInstalled {
		if missing := resp.MissingItems(); len(missing) > 0 {
			return fmt.Errorf("not installed: %s", redactor.Redact(strings.Join(missing, ", ")))
		}
	}
	// These commands return JSON in the protocol result.
	if req.Command == sdk.CommandDescribe || req.Command == sdk.CommandSchema || req.Command == sdk.CommandItemFromOperand {
		for _, result := range resp.Results {
			if len(result.Data) > 0 {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\n", redactor.JSON(result.Data)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (b *PluginBootstrap) handleRemovePlugin(cmd *cobra.Command, args []string) error {
	metadata, err := b.installed(cmd, args[0])
	if err != nil {
		return err
	}
	affected := "devex plugin run " + args[0] + " {" + strings.Join(getCommandNames(metadata.Commands), ", ") + "}"
	critical := strings.HasPrefix(args[0], "package-manager-") || args[0] == "system-setup"
	if critical {
		affected += "; devex install, uninstall, setup, and maintain may require this plugin"
	}
	force, _ := cmd.Flags().GetBool("force")
	if critical && !force {
		return fmt.Errorf("refusing to remove critical plugin %s without --force; commands that will stop working: %s", args[0], affected)
	}
	if viper.GetBool("dry-run") {
		recordPath := filepath.Join(b.manager.GetPluginDir(), ".devex-plugin-"+args[0]+".install.json")
		cmd.Printf("Would remove %s\nBinary: %s\n", args[0], metadata.Path)
		if _, err := os.Lstat(recordPath); !errors.Is(err, os.ErrNotExist) {
			cmd.Printf("Install record: %s\n", recordPath)
		}
		cmd.Printf("Commands that would stop working: %s\n", affected)
		return nil
	}
	// Root confines cleanup to the plugin directory, including sidecar paths.
	root, err := os.OpenRoot(b.manager.GetPluginDir())
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.Remove(filepath.Base(metadata.Path)); err != nil {
		return fmt.Errorf("remove plugin binary: %w", err)
	}
	if err := root.Remove(".devex-plugin-" + args[0] + ".install.json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("binary removed but install record cleanup failed: %w", err)
	}
	if err := b.manager.DiscoverPluginsWithContext(cmd.Context()); err != nil {
		return err
	}
	cmd.Printf("Removed %s. Commands that will stop working: %s\n", args[0], affected)
	return nil
}

func (b *PluginBootstrap) handleUpdatePlugins(cmd *cobra.Command, args []string) error {
	if err := requirePluginNetwork(); err != nil {
		return err
	}
	plugins := b.manager.ListPluginsWithContext(cmd.Context())
	all, _ := cmd.Flags().GetBool("all")
	if all {
		args = sortedPluginNames(plugins)
	}
	// Validate the entire selection before starting downloads.
	for _, name := range args {
		if err := b.checkOrgPolicy(name); err != nil {
			return err
		}
		if _, err := b.installed(cmd, name); err != nil {
			return err
		}
	}
	if len(args) == 0 {
		cmd.Println("No plugins installed to update")
		return nil
	}
	dryRun := viper.GetBool("dry-run")
	var failures []error
	for _, name := range args {
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		version, checksum, err := b.previewPluginDownload(cmd, name)
		if err != nil {
			action := "update"
			if dryRun {
				action = "preview update"
			}
			failures = append(failures, fmt.Errorf("%s plugin %s: %w", action, name, err))
			continue
		}
		if b.downloader.IsPluginUpToDate(name, checksum) {
			cmd.Printf("%s is up to date (%s)\n", name, plugins[name].Version)
			continue
		}
		if dryRun {
			cmd.Printf("Would update %s from %s to %s\nChecksum: %s\nPath: %s\n", name, plugins[name].Version, version, checksum, plugins[name].Path)
			continue
		}
		if err := b.downloader.DownloadValidatedPluginWithContext(cmd.Context(), name); err != nil {
			failures = append(failures, fmt.Errorf("update plugin %s: %w", name, err))
			continue
		}
		cmd.Printf("Updated %s\n", name)
	}
	if !dryRun {
		if err := b.manager.DiscoverPluginsWithContext(cmd.Context()); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (b *PluginBootstrap) handlePluginInfo(cmd *cobra.Command, args []string) error {
	metadata, err := b.installed(cmd, args[0])
	if err != nil {
		return err
	}
	cmd.Printf("Plugin: %s\nVersion: %s\nDescription: %s\nPath: %s\nCommands:\n", args[0], metadata.Version, metadata.Description, metadata.Path)
	for _, command := range metadata.Commands {
		cmd.Printf("  %s - %s\n", command.Name, command.Description)
	}
	return nil
}

func getCommandNames(commands []sdk.PluginCommand) []string {
	names := make([]string, len(commands))
	for i, command := range commands {
		names[i] = command.Name
	}
	return names
}

// Regular expression for valid plugin names
// Allows alphanumeric characters, hyphens, and underscores
// Prevents directory traversal attacks and special characters
var validPluginNameRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// handleRegistryInfo shows registry configuration information
func (b *PluginBootstrap) handleRegistryInfo(cmd *cobra.Command, args []string) error {
	registryURL := GetRegistryURL()

	cmd.Println("Plugin Registry Configuration")
	cmd.Println("=============================")
	cmd.Printf("Current URL: %s\n\n", registryURL)

	// Check environment variable
	if envURL := os.Getenv("DEVEX_PLUGIN_REGISTRY_URL"); envURL != "" {
		cmd.Printf("✓ Environment variable set: DEVEX_PLUGIN_REGISTRY_URL=%s\n", envURL)
	} else {
		cmd.Println("✗ Environment variable not set: DEVEX_PLUGIN_REGISTRY_URL")
	}

	// Check config file
	dirs, err := devexpaths.Resolve()
	if err != nil {
		return err
	}
	homeDir := dirs.Home
	configPath := filepath.Join(devexpaths.ForHome(homeDir).Config, "config.yaml")
	if configURL := getRegistryURLFromConfig(); configURL != "" {
		cmd.Printf("✓ Config file setting: %s\n", configURL)
		cmd.Printf("  Location: %s\n", configPath)
	} else {
		cmd.Printf("✗ No registry URL in config file: %s\n", configPath)
	}

	// Show default
	cmd.Printf("\nDefault URL: %s\n", DefaultRegistryURL)

	// Show example configuration
	cmd.Println("\nTo use a custom registry:")
	cmd.Println("1. Set environment variable:")
	cmd.Println("   export DEVEX_PLUGIN_REGISTRY_URL=https://your-registry.com/v1")
	cmd.Println("\n2. Or add to config file ($DEVEX_CONFIG_DIR/config.yaml):")
	cmd.Println("   plugin_registry_url: https://your-registry.com/v1")

	return nil
}

// ValidatePluginName validates plugin name to prevent directory traversal and injection attacks
func ValidatePluginName(pluginName string) error {
	if pluginName == "" {
		return fmt.Errorf("plugin name cannot be empty")
	}

	// Check length constraints
	if len(pluginName) > 64 {
		return fmt.Errorf("plugin name too long (max 64 characters): %s", pluginName)
	}

	// Check for directory traversal attempts
	if strings.Contains(pluginName, "..") ||
		strings.Contains(pluginName, "/") ||
		strings.Contains(pluginName, "\\") {
		return fmt.Errorf("plugin name contains invalid characters (directory traversal detected): %s", pluginName)
	}

	// Check for null bytes and control characters
	for _, char := range pluginName {
		if char == 0 || char < 32 {
			return fmt.Errorf("plugin name contains null bytes or control characters: %s", pluginName)
		}
	}

	// Validate against regex pattern
	if !validPluginNameRegex.MatchString(pluginName) {
		return fmt.Errorf("plugin name contains invalid characters (must be alphanumeric with hyphens/underscores, start with alphanumeric): %s", pluginName)
	}

	// Check for reserved names
	reservedNames := []string{
		".", "..", "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
	}

	upperPluginName := strings.ToUpper(pluginName)
	for _, reserved := range reservedNames {
		if upperPluginName == reserved {
			return fmt.Errorf("plugin name is reserved and cannot be used: %s", pluginName)
		}
	}

	return nil
}

// VerifyInstalledPlugin checks installed bytes without trusting executable metadata.
func (b *PluginBootstrap) VerifyInstalledPlugin(ctx context.Context, name string, checksum, signature bool) error {
	return b.downloader.VerifyInstalledPlugin(ctx, name, checksum, signature)
}
