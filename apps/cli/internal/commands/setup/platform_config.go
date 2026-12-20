package setup

import (
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// DetectRequiredPlugins selects the highest-priority system provider that
// opts into setup on this platform. Equal priorities use lexical order.
func DetectRequiredPlugins(plat platform.DetectionResult) []string {
	var plugins []string
	target := plat.OS
	if target == "linux" {
		target = plat.Distribution
	}
	family := plat.OS
	if family == "darwin" {
		family = providers.MacOS
	}
	var selected providers.Provider
	for _, name := range providers.WithRole("system-packages") {
		p, ok := providers.Lookup(name)
		if ok && p.CatalogKnown && target != "" && p.Supports(family) && slices.Contains(p.Catalog.SetupPlatforms, target) && (selected.Plugin == "" || p.Priority < selected.Priority) {
			selected = p
		}
	}
	if selected.Plugin != "" {
		plugins = append(plugins, selected.Plugin, "tool-shell")
	}
	desktop := map[string]string{"gnome": "desktop-gnome", "kde": "desktop-kde", "plasma": "desktop-kde", "xfce": "desktop-xfce"}
	if plugin := desktop[plat.DesktopEnv]; plugin != "" {
		plugins = append(plugins, plugin)
	} else if plat.DesktopEnv != "" && plat.DesktopEnv != "none" && plat.DesktopEnv != "unknown" {
		plugins = append(plugins, "desktop-themes")
	}
	return plugins
}
