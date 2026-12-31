package commands

import (
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func getInstalledApps(repo types.Repository, settings config.CrossPlatformSettings, options ListCommandOptions) ([]InstalledApp, error) {
	return agentapi.GetInstalledApps(repo, settings, options)
}
func getAvailableApps(repo types.Repository, settings config.CrossPlatformSettings, options ListCommandOptions) []AvailableApp {
	return agentapi.GetAvailableApps(repo, settings, options)
}
func getCategoryInfo(settings config.CrossPlatformSettings) []CategoryInfo {
	return agentapi.GetCategoryInfo(settings)
}
func groupAppsByCategory(apps []AvailableApp) map[string][]AvailableApp {
	return agentapi.GroupAppsByCategory(apps)
}
func getSortedCategories(categories map[string][]AvailableApp) []string {
	return agentapi.GetSortedCategories(categories)
}
