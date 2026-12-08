package types

import "github.com/jameswlane/devex/apps/cli/internal/providers"

// StarterRoles are the roles first-party plugins declare and the docs list.
// Roles are plain strings, so a plugin may declare others.
var StarterRoles = []string{
	"system-packages",
	"desktop-apps",
	"runtimes",
	"js-packages",
	"python-packages",
	"vcs-host",
	"shell",
}

// ProviderRoles returns the roles provider's plugin manifest declares.
func ProviderRoles(provider string) []string {
	return providers.Roles(provider)
}

// ProviderHasRole reports whether provider's plugin manifest declares role.
func ProviderHasRole(provider, role string) bool {
	return providers.HasRole(provider, role)
}

// ProvidersWithRole returns the providers whose plugin manifests declare
// role, sorted.
func ProvidersWithRole(role string) []string {
	return providers.WithRole(role)
}
