package types

import (
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

// DependencyAliases maps every name a dependency may use for a catalog app —
// its canonical name, its catalog-default option's install command, or any
// other install option's command matching the current platform — to the app's
// canonical Name. Keys are normalized with strings.ToLower(strings.TrimSpace).
//
// The result does not depend on which channel an app was resolved to:
// selection, planning, scheduling, and batching must all resolve a dependency
// name to the same application regardless of which channel was chosen.
func DependencyAliases(apps []CrossPlatformApp) map[string]string {
	return DependencyAliasesForHost(apps, catalogOS, currentCatalogPlatform())
}

// DependencyAliasesForHost maps every name a dependency may use for a catalog
// app on (goos, detected) to the app's canonical Name, in precedence order:
// application name first, then each app's default option on that host, then
// any other option matching that host. SelectedOptionID is ignored.
func DependencyAliasesForHost(apps []CrossPlatformApp, goos string, detected platform.DetectionResult) map[string]string {
	aliases := make(map[string]string, len(apps)*2)
	add := func(raw, appName string) {
		if key := strings.ToLower(strings.TrimSpace(raw)); key != "" {
			if _, taken := aliases[key]; !taken {
				aliases[key] = appName
			}
		}
	}
	for _, app := range apps {
		if key := strings.ToLower(strings.TrimSpace(app.Name)); key != "" {
			aliases[key] = app.Name
		}
	}
	for _, app := range apps {
		if opt, ok := app.selectRawOption(goos, detected, ""); ok {
			add(opt.InstallCommand(), app.Name)
		}
	}
	for _, app := range apps {
		for _, opt := range app.Install {
			if !opt.MatchesHost(goos, detected) {
				continue
			}
			add(opt.InstallCommand(), app.Name)
		}
	}
	return aliases
}

// InRunDependencies maps each app to the apps in the run it depends on (app or
// option level), by canonical name. Apps whose dependencies were resolved
// against the catalog keep the catalog applications chosen: the run can leave
// out dependencies already on the host or not selected, so matching their names
// against the run alone could pick another app that shares a command, and even
// close a dependency cycle.
func InRunDependencies(apps []CrossPlatformApp) map[string][]string {
	aliases := DependencyAliases(apps)
	inRun := make(map[string]bool, len(apps))
	for _, app := range apps {
		inRun[app.Name] = true
	}
	dependencies := make(map[string][]string, len(apps))
	for _, app := range apps {
		targets := app.DependencyApps
		if targets == nil {
			targets = DependencyTargets(app, aliases)
		}
		for _, target := range targets {
			if inRun[target] && target != app.Name && !slices.Contains(dependencies[app.Name], target) {
				dependencies[app.Name] = append(dependencies[app.Name], target)
			}
		}
	}
	return dependencies
}

// DependencyTargets returns the canonical names of the applications that app's
// dependencies (app and option level) name in aliases, in declared order. The
// result is never nil; names that match no application are left out.
func DependencyTargets(app CrossPlatformApp, aliases map[string]string) []string {
	targets := []string{}
	for _, name := range unionStrings(app.DependsOn, app.SelectedOption().DependsOn) {
		if target, ok := aliases[strings.ToLower(strings.TrimSpace(name))]; ok && target != app.Name {
			targets = append(targets, target)
		}
	}
	return targets
}
