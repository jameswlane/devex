package setup

import (
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// getDatabaseApps returns the catalog entries of the selected databases. Each
// entry says how it installs and lists what it needs first in its
// dependencies, which puts those prerequisites in the plan.
func (m *SetupModel) getDatabaseApps() []types.CrossPlatformApp {
	catalog := m.settings.GetAllApps()
	var apps []types.CrossPlatformApp
	for _, db := range m.getSelectedDatabases() {
		app, ok := findCatalogApp(catalog, catalogName(m.system.databaseNames, db))
		if !ok {
			log.Warn("No catalog entry for the selected database; skipping it", "database", db)
			continue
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
