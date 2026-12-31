package agentapi

import (
	"fmt"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// DroppedAppWarnings reports only installations owned by the active file.
// Already present dependencies can be absent from the execution order.
func DroppedAppWarnings(repo types.Repository, selected []types.CrossPlatformApp) []string {
	file, keep := inventory.ApplicationList()
	if file == "" || repo == nil {
		return nil
	}
	for _, app := range selected {
		keep[normalizeInstallLookup(app.Name)] = true
		for _, dep := range app.DependencyApps {
			keep[normalizeInstallLookup(dep)] = true
		}
	}
	names := droppedAppNames(repo, file, keep)
	var lines []string
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("%s is no longer in %s. It stays installed. To uninstall it: devex uninstall --app %s", name, file, tui.InstallArg(name)))
	}
	return lines
}

func droppedAppNames(repo types.Repository, file string, keep map[string]bool) []string {
	tracked, err := repo.ListApps()
	if err != nil {
		log.Warn("Could not check for applications removed from the configuration", "error", err)
		return nil
	}
	var names []string
	for _, app := range tracked {
		key := normalizeInstallLookup(app.Name)
		if keep[key] {
			continue
		}
		source, err := inventory.ReadConfig(repo, app.Name)
		if err != nil {
			log.Warn("Could not read installation source", "app", app.Name, "error", err)
			continue
		}
		if source == file {
			names = append(names, app.Name)
			keep[key] = true
		}
	}
	slices.Sort(names)
	return names
}

func (r PlanRequest) droppedApps(selected []types.CrossPlatformApp) []string {
	if len(r.Names)+len(r.Categories) > 0 {
		return nil
	}
	return DroppedAppWarnings(r.Repo, selected)
}
