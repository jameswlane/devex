package agentapi

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// dependencyAliases maps every name a dependency may use for a catalog app,
// its name or its install command, to the app's lookup key.
func dependencyAliases(apps []types.CrossPlatformApp) map[string]string {
	aliases := map[string]string{}
	for _, app := range apps {
		key := normalizeInstallLookup(app.Name)
		aliases[key] = key
	}
	for _, app := range apps {
		if command := normalizeInstallLookup(app.SelectedOption().InstallCommand()); command != "" {
			if _, taken := aliases[command]; !taken {
				aliases[command] = normalizeInstallLookup(app.Name)
			}
		}
	}
	return aliases
}

// expandDependencies adds the catalog applications that the selected apps
// declare in dependencies (transitively) and that are missing on this host,
// each before the first app that needs it. Dependencies that name no catalog
// app, are unsupported on this platform, are already present (tracked by
// DevEx or with their command on PATH) are left out, so their hooks never run
// again.
// Selected apps keep their chosen channel and order, except that a selected
// app another selected app depends on, or lists as a sandbox prerequisite,
// moves before it, so paths that run the list in order (rollback batches)
// install those first.
func expandDependencies(apps []types.CrossPlatformApp, settings config.CrossPlatformSettings, prefs channels.Preferences, repo types.Repository) ([]types.CrossPlatformApp, error) {
	if len(apps) == 0 {
		return apps, nil
	}
	all := settings.GetAllApps()
	catalog := make(map[string]types.CrossPlatformApp, len(all))
	for _, app := range all {
		catalog[normalizeInstallLookup(app.Name)] = app
	}
	aliases := dependencyAliases(append(all, apps...))
	selected := make(map[string]types.CrossPlatformApp, len(apps))
	for _, app := range apps {
		key := normalizeInstallLookup(app.Name)
		if _, seen := selected[key]; !seen {
			selected[key] = app
		}
	}
	var (
		expanded []types.CrossPlatformApp
		failures []error
	)
	emitted := map[string]bool{}
	visiting := map[string]bool{}
	var visit func(app types.CrossPlatformApp)
	visit = func(app types.CrossPlatformApp) {
		key := normalizeInstallLookup(app.Name)
		if emitted[key] || visiting[key] {
			return
		}
		visiting[key] = true
		opt := app.SelectedOption()
		for _, name := range opt.DependsOn {
			depKey := aliases[normalizeInstallLookup(name)]
			if depKey == "" || depKey == key || emitted[depKey] || visiting[depKey] {
				continue
			}
			if chosen, requested := selected[depKey]; requested {
				visit(chosen)
				continue
			}
			dependency, ok := catalog[depKey]
			if !ok || !dependency.IsSupported() {
				continue
			}
			if dependencyPresent(repo, dependency) {
				continue
			}
			resolved, _, err := channels.ResolveForInstall(dependency, prefs, channels.InstalledChannelForApp(repo, dependency))
			if err != nil {
				failures = append(failures, fmt.Errorf("dependency %s of %s: %w", dependency.Name, app.Name, err))
				continue
			}
			visit(resolved)
		}
		// Selected sandbox prerequisites order before the app too.
		for _, name := range opt.SandboxPrerequisites {
			prereqKey := normalizeInstallLookup(name)
			if chosen, requested := selected[prereqKey]; requested && prereqKey != key {
				visit(chosen)
			}
		}
		delete(visiting, key)
		emitted[key] = true
		expanded = append(expanded, app)
	}
	for _, app := range apps {
		visit(app)
	}
	if len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return expanded, nil
}

// dependencyPresent reports whether a dependency is already on this host:
// DevEx tracks it, or its declared binary or command is found.
func dependencyPresent(repo types.Repository, app types.CrossPlatformApp) bool {
	// A dependency whose last install failed partway (a post-install hook,
	// say) runs again, even though its binary may already be there.
	if repo != nil && tui.LifecycleUnfinished(repo, app.Name) {
		return false
	}
	if repo != nil {
		if existing, err := repo.GetApp(app.Name); err == nil && existing != nil {
			return true
		}
	}
	opt := app.SelectedOption()
	if installers.BinaryInstalled(opt) {
		return true
	}
	for _, command := range dependencyCommands(app.Name, opt) {
		if _, err := exec.LookPath(command); err == nil {
			return true
		}
	}
	return false
}

// dependencyCommands returns the executable names an app most likely
// provides: its name (git, tmux, mise) and its single-package install
// command (gh for GitHub CLI).
func dependencyCommands(name string, opt types.InstallOption) []string {
	var commands []string
	add := func(command string) {
		command = strings.TrimSpace(command)
		if command == "" || strings.ContainsAny(command, " \t/\\:@$") {
			return
		}
		for _, existing := range commands {
			if existing == command {
				return
			}
		}
		commands = append(commands, command)
	}
	add(strings.ToLower(name))
	if fields := strings.Fields(opt.InstallCommand()); len(fields) == 1 {
		add(fields[0])
	}
	return commands
}
