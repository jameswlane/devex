package agentapi

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// expandDependencies adds the catalog applications that the selected apps
// declare in dependencies (transitively) and that are missing on this host,
// each before the first app that needs it. Dependencies that name no catalog
// app, are unsupported on this platform, or are already present on this host
// (found by binary/command, or tracked by DevEx and confirmed present by its
// binary or provider plugin) are left out, so their hooks never run again. On
// headless Linux hosts, missing dependencies that require a graphical desktop
// are skipped with a warning before channel resolution or transitive expansion.
// Selected apps keep their chosen channel and order, except that a selected
// app another selected app depends on, or lists as a sandbox prerequisite,
// moves before it, so paths that run the list in order (rollback batches)
// install those first.
func expandDependencies(ctx context.Context, apps []types.CrossPlatformApp, settings config.CrossPlatformSettings, prefs channels.Preferences, request PlanRequest) ([]types.CrossPlatformApp, []string, error) {
	if len(apps) == 0 {
		return apps, nil, nil
	}
	all := settings.GetAllApps()
	catalog := make(map[string]types.CrossPlatformApp, len(all))
	for _, app := range all {
		catalog[normalizeInstallLookup(app.Name)] = app
	}
	aliases := types.DependencyAliases(append(all, apps...))
	selected := make(map[string]types.CrossPlatformApp, len(apps))
	for _, app := range apps {
		key := normalizeInstallLookup(app.Name)
		if _, seen := selected[key]; !seen {
			selected[key] = app
		}
	}
	headless := headlessLinux()
	var (
		expanded []types.CrossPlatformApp
		warnings []string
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
			depName, ok := aliases[normalizeInstallLookup(name)]
			if !ok {
				continue
			}
			depKey := normalizeInstallLookup(depName)
			if depKey == "" || depKey == key || emitted[depKey] || visiting[depKey] {
				continue
			}
			if chosen, requested := selected[depKey]; requested {
				visit(chosen)
				continue
			}
			if homebrew.IsApp(depName) && !needsHomebrew(request, app) {
				continue
			}
			dependency, ok := catalog[depKey]
			if !ok || !dependency.IsSupported() {
				if reason := unknownPlatformReason(dependency); ok && reason != "" {
					warnings = append(warnings, "Skipped "+reason)
				}
				continue
			}
			if !request.FreshSystem && dependencyPresent(ctx, request.Repo, dependency, name) {
				continue
			}
			if headless && dependency.RequiresGraphicalDesktop() {
				warnings = append(warnings, HeadlessSkipMessage(dependency.Name))
				continue
			}
			resolved, _, err := channels.ResolveForInstall(dependency, prefs, channels.InstalledChannelForApp(request.Repo, dependency))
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
		app.DependencyApps = types.DependencyTargets(app, aliases)
		expanded = append(expanded, app)
	}
	for _, app := range apps {
		visit(app)
	}
	if len(failures) > 0 {
		return nil, nil, errors.Join(failures...)
	}
	return expanded, warnings, nil
}

// DependencyPresent reports whether a dependency is currently on this host:
// its declared binary, command, or declared dependency identifier is found, or
// DevEx tracks it and its installed binary or provider plugin confirms it is
// still present (when the provider cannot answer, a tracked app with no
// declared binary still counts as present so libraries are not reinstalled on
// every run).
func DependencyPresent(repo types.Repository, app types.CrossPlatformApp, declared string) bool {
	return dependencyPresent(context.Background(), repo, app, declared)
}

func dependencyPresent(ctx context.Context, repo types.Repository, app types.CrossPlatformApp, declared string) bool {
	if repository := app.ThirdPartyRepository; repository != nil && app.SelectedOption().Provider != types.InstallMethodConfig {
		return repositoryEnabled(ctx, app.SelectedOption().Provider, repository.ID)
	}
	if homebrew.IsApp(app.Name) {
		return homebrew.Present() // also where PATH doesn't have it yet
	}
	// A dependency whose last install failed partway (a post-install hook,
	// say) runs again, even though its binary may already be there.
	if repo != nil && tui.InstallUnfinished(repo, app) {
		return false
	}
	opt := app.SelectedOption()
	if opt.Provider == types.InstallMethodConfig {
		return tui.Configured(repo, app)
	}
	if opt.Provider == types.InstallMethodWindowsFeature {
		// Windows has a wsl.exe on PATH before WSL is installed.
		if opt.InstallsWSL() {
			return dockerdesktop.WSLPresent(ctx)
		}
		return dockerdesktop.FeaturesOn(ctx, opt.WindowsFeatures())
	}
	if installers.IsLinuxDockerOption(opt) {
		// On Linux, Docker counts as present only when the plugin reports the
		// daemon is running and reachable, even if DevEx tracks Docker or the
		// docker binary exists on PATH. Never download or update plugins during
		// planning so plan digests stay deterministic between plan and apply.
		satisfied, known := installers.DockerReady(installers.WithoutPluginEnsure(ctx))
		return known && satisfied
	}
	if tui.BinaryPresent(opt) {
		return true
	}
	for _, command := range DependencyCommands(app.Name, opt, declared) {
		if _, err := exec.LookPath(command); err == nil {
			return true
		}
	}
	if repo == nil {
		return false
	}
	existing, err := repo.GetApp(app.Name)
	if err != nil || existing == nil {
		return false
	}
	installed, found, err := channels.StatusDefinition(repo, app, true, app.Name)
	if err != nil {
		// Nothing describes the recorded channel, so no provider can be asked.
		return strings.TrimSpace(opt.InstalledBinary()) == ""
	}
	if !found {
		installed = app
	}
	installedOpt := installed.SelectedOption()
	if presence.BinaryInstalled(installedOpt) {
		return true
	}
	if present, known := installers.InstalledOnHost(ctx, installed); known {
		return present
	}
	return strings.TrimSpace(installedOpt.InstalledBinary()) == ""
}

// DependencyCommands returns the executable names an app most likely
// provides: its name (git, tmux, mise), its single-package install
// command (gh for GitHub CLI), and the dependency name declared by the
// dependent.
func DependencyCommands(name string, opt types.InstallOption, declared string) []string {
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
	add(declared)
	return commands
}

// A release package can be present while the administrator has disabled its
// repository, or the repository can be enabled without that package.
func repositoryEnabled(ctx context.Context, provider, id string) bool {
	if provider != "dnf" && provider != "yum" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := sdk.NewCommandContext(ctx, provider, "-q", "--cacheonly", "repolist", "--enabled").Output()
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(output)) {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == id {
			return true
		}
	}
	return false
}
