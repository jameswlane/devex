package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// providerIndexTimeout bounds the one registry fetch a lookup may make when
// no index is cached.
const providerIndexTimeout = 30 * time.Second

// providerIndexMaxAge is how old a cached index may be before an online
// lookup reads the registry again; the plugin downloader keeps its cache
// for the same hour in production.
const providerIndexMaxAge = time.Hour

func init() {
	providers.SetIndexLoader(loadProviderIndex)
	providers.SetInstalledLoader(loadInstalledProviders)
}

func envBool(name string) bool {
	v, ok := os.LookupEnv(name)
	if !ok {
		return false
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}

// loadInstalledProviders reads manifests from plugin binaries already present
// in the user's plugin directory without creating directories or downloading
// anything. This lets locally built provider plugins validate and install
// before PluginBootstrap.Initialize runs.
func loadInstalledProviders() (map[string]sdk.PluginMetadata, error) {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	dirs := devexpaths.ForHome(identity.HomeDir)
	pluginDir := dirs.ReadPath(dirs.Plugins())
	if _, err := os.Stat(pluginDir); err != nil {
		return nil, nil
	}
	mgr := sdk.NewExecutableManager(pluginDir)
	mgr.SetPluginFilter(security.PluginFilter(identity.HomeDir))
	ctx, cancel := context.WithTimeout(context.Background(), providerIndexTimeout)
	defer cancel()
	return mgr.ListPluginsWithContext(ctx), nil
}

// loadProviderIndex returns the plugin manifests providers are read from: the
// registry index the plugin downloader caches. When that cache declares no
// providers or is older than providerIndexMaxAge, it reads the index from the
// registry once, in memory: lookups never write plugin state, so previews and
// read-only commands stay free of it. The fetch stops when ctx ends. Offline,
// with plugin downloads disabled or when the registry cannot be read, it uses
// the cache alone; a provider no manifest declares is then reported as
// unknown by name.
func loadProviderIndex(ctx context.Context) (map[string]sdk.PluginMetadata, error) {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	cacheDir := filepath.Join(sdk.PathsForHome(identity.HomeDir).Cache, "plugins")
	cached := readCachedRegistry(cacheDir)
	usable := len(providers.Build(cached.Plugins, nil)) > 0
	if viper.GetBool("offline") || viper.GetBool("skip-plugin-download") ||
		envBool("DEVEX_OFFLINE") || envBool("DEVEX_SKIP_PLUGIN_DOWNLOAD") ||
		(usable && time.Since(cached.LastUpdated) < providerIndexMaxAge) {
		return cached.Plugins, nil
	}
	client, err := sdk.NewRegistryClient(sdk.RegistryConfig{
		BaseURL: GetRegistryURL(),
		Timeout: providerIndexTimeout,
		Logger:  NewSDKLoggerAdapter(true),
	})
	if err == nil {
		// A load the caller cancels is retried; do not leave each attempt's
		// cache cleanup goroutine running.
		defer client.Close()
		ctx, cancel := context.WithTimeout(ctx, providerIndexTimeout)
		defer cancel()
		var registry *sdk.PluginRegistry
		if registry, err = client.GetRegistry(ctx); err == nil {
			return registry.Plugins, nil
		}
	}
	if usable {
		return cached.Plugins, nil
	}
	return cached.Plugins, err
}

// readCachedRegistry reads the registry index cache, whatever its age: an old
// index still names the providers that existed when it was fetched.
func readCachedRegistry(cacheDir string) sdk.PluginRegistry {
	var registry sdk.PluginRegistry
	data, err := os.ReadFile(filepath.Join(cacheDir, "registry.json")) //nolint:gosec // the CLI's own cache path
	if err != nil {
		return registry
	}
	if json.Unmarshal(data, &registry) != nil {
		return sdk.PluginRegistry{}
	}
	return registry
}

// refreshProviders points provider lookups at what this bootstrap knows: the
// registry index it may just have fetched and the plugins it discovered.
func (b *PluginBootstrap) refreshProviders(ctx context.Context) {
	providers.Refresh(loadProviderIndex, b.manager.ListPluginsWithContext(ctx))
}

// ReloadProvidersForTesting makes the next provider lookup read the registry
// index again, with no installed plugins.
func ReloadProvidersForTesting() {
	providers.Refresh(loadProviderIndex, nil)
}
