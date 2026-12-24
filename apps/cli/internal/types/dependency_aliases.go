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
	return dependencyAliases(
		apps,
		func(app CrossPlatformApp) []InstallOption {
			defaultApp := app
			defaultApp.SelectedOptionID = ""
			return []InstallOption{defaultApp.SelectedOption()}
		},
		func(opt InstallOption) bool { return opt.MatchesCurrentPlatform() },
	)
}

// DependencyAliasesForOS maps every name a dependency may use for a catalog
// app on osFamily ("linux", "macos", or "windows") to the app's canonical
// Name, using the same key normalization and precedence as DependencyAliases:
// app name first, then any option that is the default on some host of that
// family, then any other option applying to that family. SelectedOptionID is
// ignored.
func DependencyAliasesForOS(apps []CrossPlatformApp, osFamily string) map[string]string {
	return dependencyAliases(
		apps,
		func(app CrossPlatformApp) []InstallOption { return defaultOptionsForOS(app, osFamily) },
		func(opt InstallOption) bool { return opt.AppliesToOS(osFamily) },
	)
}

func dependencyAliases(
	apps []CrossPlatformApp,
	defaults func(CrossPlatformApp) []InstallOption,
	other func(InstallOption) bool,
) map[string]string {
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
		for _, opt := range defaults(app) {
			add(opt.InstallCommand(), app.Name)
		}
	}
	for _, app := range apps {
		for _, opt := range app.Install {
			if !other(opt) {
				continue
			}
			add(opt.InstallCommand(), app.Name)
		}
	}
	return aliases
}

// defaultOptionsForOS returns app's options that are the default on some host
// of osFamily. Distributions can have different defaults: selection prefers an
// exact distribution over "linux", and the first listed among equals.
func defaultOptionsForOS(app CrossPlatformApp, osFamily string) []InstallOption {
	var covered []PlatformSpec
	var defaults []InstallOption
	for _, opt := range app.Install {
		if !opt.AppliesToOS(osFamily) {
			continue
		}
		platforms := opt.Platforms
		if len(platforms) == 0 {
			platforms = []string{osFamily}
		}
		isDefault := false
		for _, raw := range platforms {
			spec, err := ParsePlatformSpec(raw)
			if err != nil || spec.OSFamily() != osFamily {
				continue
			}
			if !slices.ContainsFunc(covered, func(earlier PlatformSpec) bool { return earlier.covers(spec) }) {
				covered = append(covered, spec)
				isDefault = true
			}
		}
		if isDefault {
			defaults = append(defaults, opt)
		}
	}
	return defaults
}

// covers reports whether every host that other matches also matches s, for
// specs with the same target.
func (s PlatformSpec) covers(other PlatformSpec) bool {
	return s.Target == other.Target &&
		(s.Version == "" || s.Version == other.Version) &&
		(s.Arch == "" || s.Arch == other.Arch) &&
		(s.Libc == "" || s.Libc == other.Libc)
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
