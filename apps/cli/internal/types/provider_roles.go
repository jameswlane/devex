package types

import (
	"slices"
	"strings"
	"sync"
)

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

// providerRoles mirrors the `roles` list in each first-party
// packages/package-manager-<provider>/metadata.yaml. Stack validation and
// plans read it from here, not from installed plugins, so they are the same
// before a provider's plugin is downloaded, during a dry run and offline. A
// spec keeps it equal to the metadata files.
var providerRoles = map[string][]string{
	"apk":      {"system-packages"},
	"appimage": {"desktop-apps"},
	"apt":      {"system-packages"},
	"brew":     {"system-packages", "desktop-apps"},
	"deb":      {"system-packages"},
	"dnf":      {"system-packages"},
	"emerge":   {"system-packages"},
	"eopkg":    {"system-packages"},
	"flatpak":  {"desktop-apps"},
	"mas":      {"desktop-apps"},
	"mise":     {"runtimes"},
	"nixpkgs":  {"system-packages"},
	"pacman":   {"system-packages"},
	"pip":      {"python-packages"},
	"rpm":      {"system-packages"},
	"snap":     {"desktop-apps"},
	"winget":   {"system-packages", "desktop-apps"},
	"xbps":     {"system-packages"},
	"yay":      {"system-packages"},
	"yum":      {"system-packages"},
	"zypper":   {"system-packages"},
}

var pinnedProviderRoles struct {
	mu    sync.RWMutex
	roles map[string][]string
}

// PinProviderRolesForTesting replaces every provider's roles with roles
// until the returned function restores them.
func PinProviderRolesForTesting(roles map[string][]string) func() {
	pinnedProviderRoles.mu.Lock()
	defer pinnedProviderRoles.mu.Unlock()
	previous := pinnedProviderRoles.roles
	if roles == nil {
		roles = map[string][]string{}
	}
	pinnedProviderRoles.roles = roles
	return func() {
		pinnedProviderRoles.mu.Lock()
		defer pinnedProviderRoles.mu.Unlock()
		pinnedProviderRoles.roles = previous
	}
}

func currentProviderRoles() map[string][]string {
	pinnedProviderRoles.mu.RLock()
	defer pinnedProviderRoles.mu.RUnlock()
	if pinnedProviderRoles.roles != nil {
		return pinnedProviderRoles.roles
	}
	return providerRoles
}

// ProviderRoles returns the roles provider's plugin declares.
func ProviderRoles(provider string) []string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	return append([]string(nil), currentProviderRoles()[provider]...)
}

// ProviderHasRole reports whether provider's plugin declares role.
func ProviderHasRole(provider, role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	return slices.ContainsFunc(ProviderRoles(provider), func(r string) bool {
		return strings.EqualFold(r, role)
	})
}

// ProvidersWithRole returns the providers whose plugins declare role, sorted.
func ProvidersWithRole(role string) []string {
	var out []string
	for provider := range currentProviderRoles() {
		if ProviderHasRole(provider, role) {
			out = append(out, provider)
		}
	}
	slices.Sort(out)
	return out
}

// ProviderRolesForTesting returns every provider's roles, so a spec can
// compare them with the plugins' metadata.yaml files.
func ProviderRolesForTesting() map[string][]string {
	out := make(map[string][]string, len(providerRoles))
	for provider, roles := range providerRoles {
		out[provider] = append([]string(nil), roles...)
	}
	return out
}
