package installers

import (
	"context"
	"errors"
	"fmt"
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

// ProviderPluginInfo loads the provider's --plugin-info, installing a known
// provider on demand. Unavailable metadata cannot establish a capability.
func ProviderPluginInfo(ctx context.Context, provider string) (sdk.PluginInfo, error) {
	return providerPluginInfo(ctx, nil, provider)
}

type installedPluginSource interface {
	InstalledPlugins(context.Context) map[string]sdk.PluginMetadata
}

func providerPluginInfo(ctx context.Context, executor pluginExecutor, provider string) (sdk.PluginInfo, error) {
	name := providers.PluginPrefix + provider
	providerInfoForTesting.mu.RLock()
	infos := providerInfoForTesting.infos
	providerInfoForTesting.mu.RUnlock()
	if infos != nil {
		if info, ok := infos[provider]; ok {
			return info, nil
		}
		return sdk.PluginInfo{}, fmt.Errorf("plugin info unavailable for %s", name)
	}

	source, ok := executor.(installedPluginSource)
	if !ok && pluginBootstrap != nil {
		source = pluginBootstrap
	}
	if source == nil {
		return sdk.PluginInfo{}, fmt.Errorf("cannot load %s: plugin bootstrap not initialized", name)
	}
	meta, installed := source.InstalledPlugins(ctx)[name]
	if !installed {
		ensurer, canEnsure := source.(pluginEnsurer)
		known, found := providers.Lookup(provider)
		if !canEnsure || !found || known.Plugin != name {
			return sdk.PluginInfo{}, fmt.Errorf("plugin %s is not installed", name)
		}
		var err error
		meta, err = ensurer.EnsurePluginWithContext(ctx, name)
		if err != nil {
			return sdk.PluginInfo{}, fmt.Errorf("cannot load %s: %w", name, err)
		}
	}
	var probeErr *sdk.PluginProbeError
	if errors.As(meta.CheckAPIVersion(name), &probeErr) && probeErr.TimedOut() {
		return sdk.PluginInfo{}, probeErr
	}
	// Discovery returns placeholder metadata with no API version if the
	// executable fails or prints malformed JSON.
	if meta.Name != name || meta.APIVersion == 0 {
		return sdk.PluginInfo{}, fmt.Errorf("invalid --plugin-info from %s", name)
	}
	if err := sdk.CheckAPIVersion(name, meta.APIVersion); err != nil {
		return sdk.PluginInfo{}, err
	}
	return meta.PluginInfo, nil
}

// ProviderBatchPath reports how apps of provider may share plugin calls,
// from what its plugin declares rather than from the provider's name.
func ProviderBatchPath(ctx context.Context, provider string) BatchPath {
	info, err := ProviderPluginInfo(ctx, provider)
	if err != nil || !slices.Contains(info.Capabilities, sdk.CapabilityBatchInstall) {
		return BatchNone
	}
	if !slices.Contains(info.Schemas, "item") {
		return BatchPackages
	}
	if info.HasCommand(sdk.CommandAddRepository) {
		return BatchItemsWithSources
	}
	return BatchItems
}
