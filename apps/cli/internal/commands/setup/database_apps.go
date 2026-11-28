package setup

import (
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// getDatabaseApps returns the catalog entries of the selected databases. Each
// entry says how it installs; the default catalog runs a container and lists
// `dependencies: [docker]`, which puts Docker in the plan. A container command
// the docker plugin would reject is skipped with an error.
func (m *SetupModel) getDatabaseApps() []types.CrossPlatformApp {
	catalog := m.settings.GetAllApps()
	var apps []types.CrossPlatformApp
	for _, db := range m.getSelectedDatabases() {
		app, ok := findCatalogApp(catalog, db)
		if !ok {
			log.Warn("No catalog entry for the selected database; skipping it", "database", db)
			continue
		}
		cfg := m.platformConfig(app)
		if cfg.InstallMethod == "docker" {
			if _, err := types.ResolvePackageInstall("docker", cfg.InstallCommand, cfg.Packages, cfg.Options); err != nil {
				log.Error("Invalid Docker configuration for database", err, "database", db)
				continue
			}
		}
		apps = append(apps, app)
	}
	return apps
}

func findCatalogApp(catalog []types.CrossPlatformApp, name string) (types.CrossPlatformApp, bool) {
	for _, app := range catalog {
		if strings.EqualFold(strings.TrimSpace(app.Name), strings.TrimSpace(name)) {
			return app, true
		}
	}
	return types.CrossPlatformApp{}, false
}
