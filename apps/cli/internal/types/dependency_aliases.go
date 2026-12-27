package types

import (
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

// DependencyIdentifiers returns every name besides the application name that a
// depends_on entry may use for an application offering opt, trimmed, non-empty,
// and deduplicated in order: opt.InstallCommand(), each entry in opt.Packages()
// (skipped for built-in plugin and script options, whose packages hold command
// tokens), the provider section's singular "package" string (npm, pnpm), and
// each tools[].tool entry (mise) that does not set keep_on_uninstall: true.
// Versions are not stripped and backend:tool forms are not synthesized.
func DependencyIdentifiers(opt InstallOption) []string {
	var ids []string
	seen := make(map[string]bool)
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			return
		}
		seen[key] = true
		ids = append(ids, trimmed)
	}
	add(opt.InstallCommand())
	for _, target := range optionDependencyTargets(opt) {
		add(target)
	}
	return ids
}

func optionDependencyTargets(opt InstallOption) []string {
	var targets []string
	seen := make(map[string]bool)
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			return
		}
		seen[key] = true
		targets = append(targets, trimmed)
	}
	if opt.Provider != InstallMethodPlugin && opt.Provider != "script" {
		for _, pkg := range opt.Packages() {
			add(pkg)
		}
	}
	add(stringValue(opt.Config, "package"))
	for _, tool := range optionMiseTools(opt.Config) {
		add(tool)
	}
	return targets
}

func optionMiseTools(cfg map[string]any) []string {
	if cfg == nil {
		return nil
	}
	raw, ok := cfg["tools"]
	if !ok || raw == nil {
		return nil
	}
	var tools []string
	extract := func(entry map[string]any) {
		if keep, _ := entry["keep_on_uninstall"].(bool); keep {
			return
		}
		if name := strings.TrimSpace(stringValue(entry, "tool")); name != "" {
			tools = append(tools, name)
		}
	}
	switch entries := raw.(type) {
	case []any:
		for _, item := range entries {
			if m, ok := item.(map[string]any); ok {
				extract(m)
			}
		}
	case []map[string]any:
		for _, m := range entries {
			extract(m)
		}
	}
	return tools
}

// DependencyAliases maps every name a dependency may use for a catalog app —
// its canonical name, or any identifier from DependencyIdentifiers for an
// install option matching the current platform — to the app's canonical Name.
// Keys are normalized with strings.ToLower(strings.TrimSpace).
//
// The result does not depend on which channel an app was resolved to:
// selection, planning, scheduling, and batching must all resolve a dependency
// name to the same application regardless of which channel was chosen.
func DependencyAliases(apps []CrossPlatformApp) map[string]string {
	return DependencyAliasesForHost(apps, catalogOS, currentCatalogPlatform())
}

// DependencyAliasesForHost maps every name a dependency may use for a catalog
// app on (goos, detected) to the app's canonical Name, in first-wins catalog
// order across five passes:
//  1. application names
//  2. each app's default option on that host: InstallCommand, plus its sole
//     package or tool identifier when the option installs only one
//  3. any other option matching that host: same
//  4. each app's default option on that host: all DependencyIdentifiers
//     (packages or tools installed as part of a bundle)
//  5. any other option matching that host: all DependencyIdentifiers
//
// SelectedOptionID is ignored.
func DependencyAliasesForHost(apps []CrossPlatformApp, goos string, detected platform.DetectionResult) map[string]string {
	aliases := make(map[string]string, len(apps)*2)
	add := func(raw, appName string) {
		if key := strings.ToLower(strings.TrimSpace(raw)); key != "" {
			if _, taken := aliases[key]; !taken {
				aliases[key] = appName
			}
		}
	}
	addSole := func(opt InstallOption, appName string) {
		add(opt.InstallCommand(), appName)
		if targets := optionDependencyTargets(opt); len(targets) == 1 {
			add(targets[0], appName)
		}
	}
	addAll := func(opt InstallOption, appName string) {
		for _, id := range DependencyIdentifiers(opt) {
			add(id, appName)
		}
	}
	for _, app := range apps {
		add(app.Name, app.Name)
	}
	for _, app := range apps {
		if opt, ok := app.selectRawOption(goos, detected, ""); ok {
			addSole(opt, app.Name)
		}
	}
	for _, app := range apps {
		for _, opt := range app.Install {
			if !opt.MatchesHost(goos, detected) {
				continue
			}
			addSole(opt, app.Name)
		}
	}
	for _, app := range apps {
		if opt, ok := app.selectRawOption(goos, detected, ""); ok {
			addAll(opt, app.Name)
		}
	}
	for _, app := range apps {
		for _, opt := range app.Install {
			if !opt.MatchesHost(goos, detected) {
				continue
			}
			addAll(opt, app.Name)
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
