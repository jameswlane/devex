package installers

import (
	"context"
	"slices"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// BatchPath is how the CLI may combine several apps of one provider into
// shared plugin calls, as the provider plugin's manifest declares it.
type BatchPath int

const (
	// BatchNone keeps every app's install its own plugin call.
	BatchNone BatchPath = iota
	// BatchPackages combines the apps' package names into one legacy
	// install call (the plugin declares sdk.CapabilityBatchInstall without
	// the item schema).
	BatchPackages
	// BatchItems sends the apps as structured items in one install call
	// (sdk.CapabilityBatchInstall and the item schema).
	BatchItems
	// BatchItemsWithSources is BatchItems after one sdk.CommandAddRepository
	// call wrote every app's package sources, so the combined install can
	// send skip_update: true.
	BatchItemsWithSources
)

var providerInfoForTesting struct {
	mu    sync.RWMutex
	infos map[string]sdk.PluginInfo
}

// SetProviderPluginInfoForTesting makes ProviderPluginInfo answer from infos,
// keyed by provider name, until the returned function restores it.
func SetProviderPluginInfoForTesting(infos map[string]sdk.PluginInfo) func() {
	providerInfoForTesting.mu.Lock()
	prev := providerInfoForTesting.infos
	providerInfoForTesting.infos = infos
	providerInfoForTesting.mu.Unlock()
	return func() {
		providerInfoForTesting.mu.Lock()
		providerInfoForTesting.infos = prev
		providerInfoForTesting.mu.Unlock()
	}
}

// ProviderPluginInfo returns the --plugin-info manifest of provider's
// package-manager plugin. A known provider's plugin is installed when it is
// missing, so a first run reads the same declarations as later ones. ok is
// false when the provider is unknown or its plugin is unavailable, refused
// by policy or cannot be installed.
func ProviderPluginInfo(ctx context.Context, provider string) (sdk.PluginInfo, bool) {
	providerInfoForTesting.mu.RLock()
	infos := providerInfoForTesting.infos
	providerInfoForTesting.mu.RUnlock()
	if infos != nil {
		info, ok := infos[provider]
		return info, ok
	}
	if provider == "" || pluginBootstrap == nil {
		return sdk.PluginInfo{}, false
	}
	known, ok := providers.Lookup(provider)
	if !ok || known.Plugin == "" {
		return sdk.PluginInfo{}, false
	}
	if meta, installed := pluginBootstrap.InstalledPlugins(ctx)[known.Plugin]; installed {
		return meta.PluginInfo, true
	}
	meta, err := pluginBootstrap.EnsurePluginWithContext(ctx, known.Plugin)
	if err != nil {
		return sdk.PluginInfo{}, false
	}
	return meta.PluginInfo, true
}

// ProviderBatchPath reports how apps of provider may share plugin calls,
// from what its plugin declares rather than from the provider's name.
func ProviderBatchPath(ctx context.Context, provider string) BatchPath {
	info, ok := ProviderPluginInfo(ctx, provider)
	if !ok || !slices.Contains(info.Capabilities, sdk.CapabilityBatchInstall) {
		return BatchNone
	}
	if !slices.Contains(info.Schemas, "item") {
		return BatchPackages
	}
	if slices.ContainsFunc(info.Commands, func(cmd sdk.PluginCommand) bool { return cmd.Name == sdk.CommandAddRepository }) {
		return BatchItemsWithSources
	}
	return BatchItems
}
