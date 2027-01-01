package agentapi

import (
	"slices"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// SharedDestinationWarnings reports every config_files destination that more
// than one application can write, comparing planned applications against each
// other and against applications already installed in repo. An installed
// application that is also planned uses its planned definition, plus the copies
// that it still has: a new definition doesn't remove those.
func SharedDestinationWarnings(planned []types.CrossPlatformApp, repo types.Repository) []string {
	if len(planned) == 0 {
		return nil
	}
	plannedEntries := make([]configfiles.AppDestinations, 0, len(planned))
	plannedNames := make(map[string]bool, len(planned))
	hasPlannedFiles := false
	for _, app := range planned {
		plannedNames[normalizeInstallLookup(app.Name)] = true
		entry := configfiles.AppDestinationsFromApp(app)
		if len(entry.Destinations) > 0 {
			hasPlannedFiles = true
		}
		plannedEntries = append(plannedEntries, entry)
	}
	if !hasPlannedFiles {
		return nil
	}
	installedEntries := installedConfigDestinations(repo, plannedNames)
	shared := configfiles.SharedBetween(plannedEntries, installedEntries)
	if len(shared) == 0 {
		return nil
	}
	warnings := make([]string, 0, len(shared))
	for _, item := range shared {
		warnings = append(warnings, item.Warning())
	}
	return warnings
}

func installedConfigDestinations(repo types.Repository, planned map[string]bool) []configfiles.AppDestinations {
	if repo == nil {
		return nil
	}
	tracked, err := repo.ListApps()
	if err != nil {
		log.Warn("Could not read installed applications for shared config_files check", "error", err)
		return nil
	}
	var out []configfiles.AppDestinations
	for _, app := range tracked {
		dests := copiedDestinations(app.Name)
		if !planned[normalizeInstallLookup(app.Name)] {
			dests = append(dests, declaredDestinations(repo, app.Name)...)
		}
		if len(dests) > 0 {
			out = append(out, configfiles.AppDestinations{Name: app.Name, Destinations: dests})
		}
	}
	return out
}

func declaredDestinations(repo types.Repository, appName string) []string {
	def, ok := inventory.RecordedDefinition(repo, appName)
	if !ok {
		return nil
	}
	return configfiles.AppDestinationsFromApp(def).Destinations
}

func copiedDestinations(appName string) []string {
	record, err := configfiles.ReadResult(appName)
	if err != nil {
		return nil
	}
	var dests []string
	for _, file := range record.Files {
		dests = append(dests, file.Destination)
	}
	return dests
}

func sharedDestinationDiagnostics(settings config.CrossPlatformSettings, catalogApps []types.CrossPlatformApp, entries []listedEntry, present bool) []Diagnostic {
	if !present && rejectMissingApplications() != nil {
		return nil
	}
	known := loadKnownApplicationsForValidation(settings, catalogApps)
	var selected []types.CrossPlatformApp
	if present {
		selected = selectListedApplications(known, entries)
	} else {
		selected = selectDefaultApplications(known)
	}
	// Malformed choices and conflicts between applications have their own errors.
	choices, err := channels.ConflictChoices(viper.GetViper())
	if err != nil {
		return nil
	}
	selected, _, err = ResolveSelection(withDeclaredDependencies(selected, known), choices, known, nil, func(omit map[string]bool) ([]types.CrossPlatformApp, error) {
		requested, err := WithoutOmitted(selected)(omit)
		return withDeclaredDependencies(requested, known), err
	})
	if err != nil {
		return nil
	}
	shared := configfiles.SharedDestinations(selected)
	if len(shared) == 0 {
		return nil
	}
	diagnostics := make([]Diagnostic, 0, len(shared))
	for _, item := range shared {
		file, field := item.Apps[0], "config_files"
		if present {
			file, field = configFileName(), "applications"
		}
		diagnostics = append(diagnostics, Diagnostic{
			Severity: SeverityWarning,
			Category: CategoryApplicationConflict,
			File:     file,
			Field:    field,
			Message:  item.Warning(),
		})
	}
	return diagnostics
}

func loadKnownApplicationsForValidation(settings config.CrossPlatformSettings, catalogApps []types.CrossPlatformApp) []types.CrossPlatformApp {
	groups := make([][]types.CrossPlatformApp, 0, 8)
	if len(catalogApps) > 0 {
		groups = append(groups, catalogApps)
	}
	for _, dir := range config.EffectiveConfigDirs(settings) {
		tier, err := config.LoadTierApplications(dir)
		if err != nil {
			continue
		}
		if apps := tier.Apps(); len(apps) > 0 {
			groups = append(groups, apps)
		}
	}
	if extra := settings.GetAllApps(); len(extra) > 0 {
		groups = append(groups, extra)
	}
	return config.MergeApplications(groups...)
}

func selectListedApplications(known []types.CrossPlatformApp, entries []listedEntry) []types.CrossPlatformApp {
	var inline []types.CrossPlatformApp
	for _, entry := range entries {
		if entry.definition != nil {
			inline = append(inline, *entry.definition)
		}
	}
	merged := config.MergeApplications(known, inline)
	lookup := types.InstallLookup(merged)
	selected := make([]types.CrossPlatformApp, 0, len(entries))
	for _, entry := range entries {
		var app types.CrossPlatformApp
		var ok bool
		if entry.definition != nil {
			app, ok = *entry.definition, true
		} else if entry.name != "" {
			app, ok = lookup(entry.name)
		}
		if ok && app.IsSupported() {
			selected = append(selected, app)
		}
	}
	return dedupeApps(selected)
}

func selectDefaultApplications(known []types.CrossPlatformApp) []types.CrossPlatformApp {
	var selected []types.CrossPlatformApp
	for _, app := range known {
		if app.Default && app.IsSupported() {
			selected = append(selected, app)
		}
	}
	return selected
}

// withDeclaredDependencies resolves apps on their install channels and adds
// what they depend on, as an install does. It looks at definitions only, not at
// what this machine already has.
func withDeclaredDependencies(apps, known []types.CrossPlatformApp) []types.CrossPlatformApp {
	prefs := planChannelPreferences(PlanRequest{})
	aliases := types.DependencyAliases(append(slices.Clone(known), apps...))
	catalog := make(map[string]types.CrossPlatformApp, len(known))
	for _, app := range known {
		catalog[normalizeInstallLookup(app.Name)] = app
	}
	seen := make(map[string]bool, len(apps))
	for _, app := range apps {
		seen[normalizeInstallLookup(app.Name)] = true
	}
	pending := slices.Clone(apps)
	resolved := make([]types.CrossPlatformApp, 0, len(apps))
	for len(pending) > 0 {
		app := pending[0]
		pending = pending[1:]
		if chosen, _, err := channels.ResolveForInstall(app, prefs, ""); err == nil {
			app = chosen
		}
		resolved = append(resolved, app)
		for _, name := range app.SelectedOption().DependsOn {
			key := normalizeInstallLookup(aliases[normalizeInstallLookup(name)])
			dependency, ok := catalog[key]
			if !ok || seen[key] || !dependency.IsSupported() {
				continue
			}
			seen[key] = true
			pending = append(pending, dependency)
		}
	}
	return resolved
}
