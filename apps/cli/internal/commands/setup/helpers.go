package setup

import (
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Only files on a selected install option can apply a theme.
func availableThemes(apps []types.CrossPlatformApp, plat platform.DetectionResult) []string {
	var names []string
	for _, app := range apps {
		opt, _ := app.SelectedOptionForPlatform(plat.OS, plat)
		for _, theme := range opt.Themes {
			if theme.Name != "" && len(theme.Files) != 0 && !slices.Contains(names, theme.Name) {
				names = append(names, theme.Name)
			}
		}
	}
	return names
}

// getProgrammingLanguageNames returns the names of the programming languages
// setup can install, from configuration or the catalog.
func getProgrammingLanguageNames(settings config.CrossPlatformSettings) []string {
	languages := languageEntriesFor(settings)
	names := make([]string, 0, len(languages))
	for _, language := range languages {
		names = append(names, language.Name)
	}
	return names
}

// getDesktopAppNames returns filtered desktop application names from settings
func getDesktopAppNames(settings config.CrossPlatformSettings) []string {
	apps := getAvailableDesktopApps(settings, platform.DetectPlatform())
	desktopAppNames := make([]string, 0, len(apps))
	for _, app := range apps {
		desktopAppNames = append(desktopAppNames, app.Name)
	}
	log.Debug("Loaded desktop applications", "count", len(desktopAppNames))
	return desktopAppNames
}

// getPluginTimeout returns the plugin installation timeout from environment or default
func getPluginTimeout() time.Duration {
	// Check for custom timeout in environment (in seconds)
	if timeoutStr := os.Getenv("DEVEX_PLUGIN_TIMEOUT"); timeoutStr != "" {
		if seconds, err := strconv.Atoi(timeoutStr); err == nil && seconds > 0 {
			timeout := time.Duration(seconds) * time.Second
			log.Debug("Using custom plugin timeout from environment", "timeout", timeout)
			return timeout
		}
	}

	// Default timeout
	log.Debug("Using default plugin timeout", "timeout", PluginInstallTimeout)
	return PluginInstallTimeout
}
