package types

import (
	"strings"
	"sync"
)

// firstPartyProviderRequirements mirrors the `requires` list in each
// first-party packages/package-manager-<provider>/metadata.yaml: the catalog
// apps that install a provider's own tool. A name that is not a catalog app
// (yay's base-devel) is a native package, and plans leave it out. The mirror
// lets a plan show the tool on a host where the provider's plugin is not
// downloaded yet, during a dry run, and offline. A spec keeps it equal to the
// metadata files.
var firstPartyProviderRequirements = map[string][]string{
	"docker": {"docker"},
	"mise":   {"mise"},
	"yay":    {"git", "base-devel"},
}

var providerRequirementsSource struct {
	mu     sync.RWMutex
	lookup func(provider string) []string
	pinned map[string][]string
}

// SetProviderRequirementsLookup installs the function that reads `requires`
// from an installed provider plugin's manifest. A nil lookup removes it.
func SetProviderRequirementsLookup(lookup func(provider string) []string) {
	providerRequirementsSource.mu.Lock()
	defer providerRequirementsSource.mu.Unlock()
	providerRequirementsSource.lookup = lookup
}

// PinProviderRequirementsForTesting replaces every provider's requirements
// with requirements until the returned function restores them.
func PinProviderRequirementsForTesting(requirements map[string][]string) func() {
	providerRequirementsSource.mu.Lock()
	defer providerRequirementsSource.mu.Unlock()
	previous := providerRequirementsSource.pinned
	if requirements == nil {
		requirements = map[string][]string{}
	}
	providerRequirementsSource.pinned = requirements
	return func() {
		providerRequirementsSource.mu.Lock()
		defer providerRequirementsSource.mu.Unlock()
		providerRequirementsSource.pinned = previous
	}
}

// ProviderRequirements returns the catalog apps that provide provider's own
// tool (mise for the mise provider), which must be installed before anything
// that provider installs. They come from the provider plugin's manifest
// `requires`. Providers that run a named plugin or a script have none.
func ProviderRequirements(provider string) []string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" || provider == InstallMethodPlugin || provider == "script" {
		return nil
	}
	providerRequirementsSource.mu.RLock()
	pinned, lookup := providerRequirementsSource.pinned, providerRequirementsSource.lookup
	providerRequirementsSource.mu.RUnlock()
	if pinned != nil {
		return unionStrings(nil, pinned[provider])
	}
	// An installed plugin older than the release that declared `requires`
	// reports none, so the first-party list is always included.
	var installed []string
	if lookup != nil {
		installed = lookup(provider)
	}
	return unionStrings(firstPartyProviderRequirements[provider], installed)
}

// FirstPartyProviderRequirementsForTesting returns the built-in mirror of the
// first-party plugins' `requires`, so a spec can compare it with their
// metadata.yaml files.
func FirstPartyProviderRequirementsForTesting() map[string][]string {
	out := make(map[string][]string, len(firstPartyProviderRequirements))
	for provider, tools := range firstPartyProviderRequirements {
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
