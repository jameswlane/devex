package types

import (
	"strings"
	"sync"
)

// providerRequirements mirrors the `requires` list in each first-party
// packages/package-manager-<provider>/metadata.yaml: the catalog apps that
// install a provider's own tool. Plans read it from here, not from installed
// plugins, so they are the same before a provider's plugin is downloaded,
// during a dry run, offline, and with an installed plugin older than the
// release that declared `requires`. A spec keeps it equal to the metadata
// files.
var providerRequirements = map[string][]string{
	"docker": {"docker"},
	"mise":   {"mise"},
}

var pinnedProviderRequirements struct {
	mu           sync.RWMutex
	requirements map[string][]string
}

// PinProviderRequirementsForTesting replaces every provider's requirements
// with requirements until the returned function restores them.
func PinProviderRequirementsForTesting(requirements map[string][]string) func() {
	pinnedProviderRequirements.mu.Lock()
	defer pinnedProviderRequirements.mu.Unlock()
	previous := pinnedProviderRequirements.requirements
	if requirements == nil {
		requirements = map[string][]string{}
	}
	pinnedProviderRequirements.requirements = requirements
	return func() {
		pinnedProviderRequirements.mu.Lock()
		defer pinnedProviderRequirements.mu.Unlock()
		pinnedProviderRequirements.requirements = previous
	}
}

// ProviderRequirements returns the catalog apps that provide provider's own
// tool (mise for the mise provider), which must be installed before anything
// that provider installs. Providers that run a named plugin or a script have
// none.
func ProviderRequirements(provider string) []string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	pinnedProviderRequirements.mu.RLock()
	pinned := pinnedProviderRequirements.requirements
	pinnedProviderRequirements.mu.RUnlock()
	if pinned != nil {
		return unionStrings(nil, pinned[provider])
	}
	return unionStrings(nil, providerRequirements[provider])
}

// ProviderRequirementsForTesting returns every provider's requirements, so a
// spec can compare them with the plugins' metadata.yaml files.
func ProviderRequirementsForTesting() map[string][]string {
	out := make(map[string][]string, len(providerRequirements))
	for provider, tools := range providerRequirements {
		out[provider] = append([]string(nil), tools...)
	}
	return out
}

// withProviderRequirements adds the tools opt's provider requires to opt's
// dependencies, first, so a plan installs them before anything that waits
// for them. An app never requires itself.
func withProviderRequirements(appName string, opt InstallOption) []string {
	var required []string
	for _, tool := range ProviderRequirements(opt.Provider) {
		if !strings.EqualFold(strings.TrimSpace(tool), strings.TrimSpace(appName)) {
			required = append(required, tool)
		}
	}
	return unionStrings(required, opt.DependsOn)
}
