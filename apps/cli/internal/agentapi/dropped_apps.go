package agentapi

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// DroppedAppWarnings reports only installations owned by the active file.
// Already present dependencies can be absent from the execution order.
func DroppedAppWarnings(repo types.Repository, selection SelectionResult) []string {
	source := inventory.ApplicationList(selection.Settings)
	if source.Path == "" || repo == nil {
		return nil
	}
	keepDependencies(repo, source.Listed, selection)
	names := droppedAppNames(repo, source.Path, source.Listed)
	var lines []string
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("%s is no longer in %s. It stays installed. To uninstall it: devex uninstall --app %s", name, source.Path, tui.InstallArg(name)))
	}
	return lines
}

// The execution plan can omit already-installed or filtered applications.
// Walk the declarations even for those apps, including their sandbox tools.
func keepDependencies(repo types.Repository, keep map[string]bool, selection SelectionResult) {
	catalog := slices.Concat(selection.Settings.GetAllApps(), selection.Apps)
	aliases := types.DependencyAliases(catalog)
	byName := make(map[string]types.CrossPlatformApp, len(catalog))
	for _, app := range catalog {
		byName[normalizeInstallLookup(app.Name)] = app
	}
	for _, app := range selection.Apps {
		keep[normalizeInstallLookup(app.Name)] = true
	}
	pending := slices.Collect(maps.Keys(keep))
	for len(pending) > 0 {
		app := byName[pending[0]]
		if app.Name == "" {
			// Only its saved definition may be left.
			app.Name = pending[0]
		}
		pending = pending[1:]
		for _, dep := range declaredRequirements(repo, app) {
			key := normalizeInstallLookup(dep)
			if name := aliases[key]; name != "" {
				key = normalizeInstallLookup(name)
			}
			if !keep[key] {
				keep[key] = true
				pending = append(pending, key)
			}
		}
	}
}

// declaredRequirements counts the option that an install would use here and the
// one that is installed. Other options need nothing on this machine.
func declaredRequirements(repo types.Repository, app types.CrossPlatformApp) []string {
	names := slices.Concat(app.DependencyApps, app.DependsOn)
	installed, _ := inventory.RecordedDefinition(repo, app.Name)
	for _, def := range []types.CrossPlatformApp{app, installed} {
		opt := def.SelectedOption()
		names = slices.Concat(names, opt.DependsOn, opt.SandboxPrerequisites)
	}
	return names
}

func configTarget(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func droppedAppNames(repo types.Repository, file string, keep map[string]bool) []string {
	tracked, err := repo.ListApps()
	if err != nil {
		log.Warn("Could not check for applications removed from the configuration", "error", err)
		return nil
	}
	target := configTarget(file)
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
		if source != "" && configTarget(source) == target {
			names = append(names, app.Name)
			keep[key] = true
		}
	}
	slices.Sort(names)
	return names
}

func (r PlanRequest) droppedApps(selection SelectionResult) []string {
	if len(r.Names)+len(r.Categories) > 0 {
		return nil
	}
	return DroppedAppWarnings(r.Repo, selection)
}
