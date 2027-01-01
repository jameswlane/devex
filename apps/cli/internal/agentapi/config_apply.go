package agentapi

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ConfigSelection contains only current declarations on the installed channels.
type ConfigSelection struct {
	Apps        []types.CrossPlatformApp
	Skipped     map[string]error
	unavailable map[string]types.CrossPlatformApp
}

// SelectConfig expects the settings merged by ConfiguredApplications.
func SelectConfig(repo types.Repository, settings config.CrossPlatformSettings, names []string) (ConfigSelection, error) {
	result := ConfigSelection{Skipped: map[string]error{}, unavailable: map[string]types.CrossPlatformApp{}}
	if repo == nil {
		return result, errors.New("the DevEx datastore is unavailable")
	}
	requested, source, err := configNames(repo, settings, names)
	if err != nil {
		return result, err
	}
	catalog := map[string]types.CrossPlatformApp{}
	for _, app := range settings.GetAllApps() {
		catalog[normalizeInstallLookup(app.Name)] = app
	}
	for _, name := range requested {
		app, err := selectConfigApp(repo, name, catalog[normalizeInstallLookup(name)], source)
		if err != nil {
			result.Skipped[name] = err
			result.unavailable[name] = app
			continue
		}
		result.Apps = append(result.Apps, app)
	}
	return result, nil
}

func configNames(repo types.Repository, settings config.CrossPlatformSettings, names []string) ([]string, inventory.ConfigSource, error) {
	var requested []string
	var source inventory.ConfigSource
	if len(names) > 0 {
		for _, input := range SplitNames(names) {
			name, err := CanonicalAppName(repo, settings, input)
			if err != nil {
				return nil, source, err
			}
			if !slices.Contains(requested, name) {
				requested = append(requested, name)
			}
		}
		return requested, source, nil
	}
	tracked, err := repo.ListApps()
	if err != nil {
		return nil, source, err
	}
	source = inventory.ApplicationList(settings)
	if source.Path != "" {
		keepDependencies(repo, source.Listed, SelectionResult{Settings: settings})
	}
	for _, app := range tracked {
		requested = append(requested, app.Name)
	}
	slices.Sort(requested)
	return requested, source, nil
}

// needsInstall adds the command that makes an application eligible.
func needsInstall(name string, err error) error {
	return fmt.Errorf("%w. Run 'devex install %s'", err, tui.InstallArg(name))
}

func selectConfigApp(repo types.Repository, name string, app types.CrossPlatformApp, source inventory.ConfigSource) (types.CrossPlatformApp, error) {
	tracked, err := repo.GetApp(name)
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return app, err
	}
	if tracked == nil {
		return app, needsInstall(name, errors.New("not installed by DevEx"))
	}
	if source.Path != "" && !source.Listed[normalizeInstallLookup(name)] {
		file, err := inventory.ReadConfig(repo, name)
		if err != nil {
			return app, err
		}
		if file != "" && configTarget(file) == configTarget(source.Path) {
			return types.CrossPlatformApp{}, fmt.Errorf("removed from %s", file)
		}
	}
	if app.Name == "" {
		return app, errors.New("not in the current configuration")
	}
	if !app.IsSupported() {
		return app, errors.New("no install option for this platform")
	}
	app.Name = name
	channel := channels.InstalledChannelForApp(repo, app)
	selected, _, err := channels.Resolve(app, channels.Preferences{}, channel)
	if err != nil {
		return app, needsInstall(name, fmt.Errorf("recorded channel %q is unavailable: %w", channel, err))
	}
	if err := tui.CheckInstalledDefinition(repo, selected); err != nil {
		return app, needsInstall(name, err)
	}
	return selected, nil
}
