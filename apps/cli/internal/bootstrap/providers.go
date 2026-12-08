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

func init() {
	providers.SetIndexLoader(loadProviderIndex)
}

// loadProviderIndex returns the plugin manifests providers are read from: the
// registry index the plugin downloader caches. When the cache declares no
// providers (none yet, or one fetched before the registry served them) it
// reads the index from the registry once, in memory: lookups never write
// plugin state, so previews and read-only commands stay free of it. Offline,
// or with plugin downloads disabled, it uses the cache alone; a provider no
// manifest declares is then reported as unknown by name.
func loadProviderIndex() (map[string]sdk.PluginMetadata, error) {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, err
	}
	cacheDir := filepath.Join(sdk.PathsForHome(identity.HomeDir).Cache, "plugins")
	cached := readCachedRegistry(cacheDir)
	if len(providers.Build(cached, nil)) > 0 || viper.GetBool("offline") || viper.GetBool("skip-plugin-download") {
		return cached, nil
	}
	client, err := sdk.NewRegistryClient(sdk.RegistryConfig{
		BaseURL: GetRegistryURL(),
		Timeout: providerIndexTimeout,
		Logger:  NewSDKLoggerAdapter(true),
	})
	if err != nil {
		return cached, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), providerIndexTimeout)
	defer cancel()
	registry, err := client.GetRegistry(ctx)
	if err != nil {
		return cached, err
	}
	return registry.Plugins, nil
}

// readCachedRegistry reads the registry index cache, whatever its age: an old
// index still names the providers that existed when it was fetched.
func readCachedRegistry(cacheDir string) map[string]sdk.PluginMetadata {
	data, err := os.ReadFile(filepath.Join(cacheDir, "registry.json")) //nolint:gosec // the CLI's own cache path
	if err != nil {
		return nil
	}
	var registry sdk.PluginRegistry
	if json.Unmarshal(data, &registry) != nil {
		return nil
	}
	return registry.Plugins
}

// refreshProviders points provider lookups at what this bootstrap knows: the
// registry index it may just have fetched and the plugins it discovered.
func (b *PluginBootstrap) refreshProviders(ctx context.Context) {
	providers.SetIndexLoader(loadProviderIndex)
	providers.SetInstalled(b.manager.ListPluginsWithContext(ctx))
}

// ReloadProvidersForTesting makes the next provider lookup read the registry
// index again, with no installed plugins.
func ReloadProvidersForTesting() {
	providers.SetInstalled(nil)
	providers.SetIndexLoader(loadProviderIndex)
}
