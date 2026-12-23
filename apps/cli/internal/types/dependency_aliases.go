package types

import (
	"slices"
	"strings"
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
	aliases := make(map[string]string, len(apps)*2)
	for _, app := range apps {
		if key := strings.ToLower(strings.TrimSpace(app.Name)); key != "" {
			aliases[key] = app.Name
		}
	}
	for _, app := range apps {
		defaultApp := app
		defaultApp.SelectedOptionID = ""
		if cmd := strings.ToLower(strings.TrimSpace(defaultApp.SelectedOption().InstallCommand())); cmd != "" {
			if _, taken := aliases[cmd]; !taken {
				aliases[cmd] = app.Name
			}
		}
	}
	for _, app := range apps {
		for _, opt := range app.Install {
			if !opt.MatchesCurrentPlatform() {
				continue
			}
			if cmd := strings.ToLower(strings.TrimSpace(opt.InstallCommand())); cmd != "" {
				if _, taken := aliases[cmd]; !taken {
					aliases[cmd] = app.Name
				}
			}
		}
	}
	return aliases
}

// InRunDependencies maps each app to the apps in the run it depends on (app or
// option level), by canonical name. Apps that install selection resolved keep
// the catalog applications it chose: the run leaves out dependencies already on
// the host, so matching their names against the run alone could pick another app
// that shares a command, and even close a dependency cycle.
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
