package types

import (
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// ProviderRequirements returns the catalog apps that provide provider's own
// tool (mise for the mise provider), as its plugin manifest's `requires`
// lists them. They must be installed before anything that provider installs.
// Providers that run a named plugin or a script have none.
func ProviderRequirements(provider string) []string {
	return unionStrings(nil, providers.Requirements(provider))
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
