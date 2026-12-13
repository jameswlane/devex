package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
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
}

// loadProviderIndex returns the plugin manifests providers are read from: the
// registry index the plugin downloader caches. When that cache declares no
// providers or is older than providerIndexMaxAge, it reads the index from the
// registry once, in memory: lookups never write plugin state, so previews and
// read-only commands stay free of it. Offline, with plugin downloads disabled
// or when the registry cannot be read, it uses the cache alone; a provider no
// manifest declares is then reported as unknown by name.
func loadProviderIndex() (map[string]sdk.PluginMetadata, error) {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	paths := sdk.PathsForHome(identity.HomeDir)
	cacheDir := filepath.Join(paths.Cache, "plugins")
	cached := readCachedRegistry(cacheDir)
	installed := readInstalledPlugins(paths.Plugins())
	usable := len(providers.Build(cached.Plugins, nil)) > 0
	if viper.GetBool("offline") || viper.GetBool("skip-plugin-download") ||
		(usable && time.Since(cached.LastUpdated) < providerIndexMaxAge) {
		return mergeProviderManifests(cached.Plugins, installed), nil
	}
	client, err := sdk.NewRegistryClient(sdk.RegistryConfig{
		BaseURL: GetRegistryURL(),
		Timeout: providerIndexTimeout,
		Logger:  NewSDKLoggerAdapter(true),
	})
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), providerIndexTimeout)
		defer cancel()
		var registry *sdk.PluginRegistry
		if registry, err = client.GetRegistry(ctx); err == nil {
			return mergeProviderManifests(registry.Plugins, installed), nil
		}
	}
	if usable || len(installed) > 0 {
		return mergeProviderManifests(cached.Plugins, installed), nil
	}
	return cached.Plugins, err
}

// readInstalledPlugins inspects plugin executables already present in pluginDir
// without creating directories or writing files, so planning and
// --skip-plugin-download see installed providers' roles and requirements before
// PluginBootstrap.Initialize runs.
func readInstalledPlugins(pluginDir string) map[string]sdk.PluginMetadata {
	if pluginDir == "" {
		return nil
	}
	info, err := os.Stat(pluginDir)
	if err != nil || !info.IsDir() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), providerIndexTimeout)
	defer cancel()
	return sdk.NewExecutableManager(pluginDir).ListPluginsWithContext(ctx)
}

func mergeProviderManifests(index, installed map[string]sdk.PluginMetadata) map[string]sdk.PluginMetadata {
	if len(installed) == 0 {
		return index
	}
	merged := make(map[string]sdk.PluginMetadata, len(index)+len(installed))
	for name, metadata := range index {
		if metadata.Name != "" {
			name = metadata.Name
		}
		merged[name] = metadata
	}
	for name, metadata := range installed {
		if metadata.Name != "" {
			name = metadata.Name
		}
		if registry, ok := merged[name]; ok {
			if metadata.Type == "" {
				metadata.Type = registry.Type
			}
			if len(metadata.Platforms) == 0 {
				metadata.Platforms = registry.Platforms
			}
			if len(metadata.Provides) == 0 {
				metadata.Provides = registry.Provides
			}
			if len(metadata.Roles) == 0 {
				metadata.Roles = registry.Roles
			}
			if len(metadata.Requires) == 0 {
				metadata.Requires = registry.Requires
			}
		}
		merged[name] = metadata
	}
	return merged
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
