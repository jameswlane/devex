package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// FlatpakItem is the per-item payload accepted by the Flatpak plugin.
type FlatpakItem struct {
	sdk.PackagesItem `devex:"operands=remote-add:url,fetches=add-flathub:https://dl.flathub.org/repo/flathub.flatpakrepo"`

	Remote string `json:"remote,omitempty"`
	Name   string `json:"name,omitempty"`
	URL    string `json:"url,omitempty" devex:"source=url"`
	Query  string `json:"query,omitempty"`
}

func (i FlatpakItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i FlatpakItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	if i.Name != "" {
		return i.Name
	}
	return i.Query
}

// FlatpakSettings holds provider-wide settings for Flatpak commands.
type FlatpakSettings struct {
	User        bool   `json:"user,omitempty"`
	System      bool   `json:"system,omitempty"`
	Remote      string `json:"remote,omitempty"`
	Yes         bool   `json:"yes,omitempty"`
	Unused      bool   `json:"unused,omitempty"`
	App         bool   `json:"app,omitempty"`
	Runtime     bool   `json:"runtime,omitempty"`
	All         bool   `json:"all,omitempty"`
	IfNotExists bool   `json:"if_not_exists,omitempty"`
	GPGImport   string `json:"gpg_import,omitempty"`
	Name        string `json:"name,omitempty"`
	URL         string `json:"url,omitempty" devex:"source=url"`
	Query       string `json:"query,omitempty"`
}

// FlatpakInstaller implements Flatpak package manager functionality over protocol v2.
type FlatpakInstaller struct {
	*sdk.PackageManagerPlugin
	provider       *sdk.Provider[FlatpakItem, FlatpakSettings]
	logger         sdk.Logger
	flatpakVersion *FlatpakVersion
	versionCached  bool
}

// FlatpakVersion information.
type FlatpakVersion struct {
	Major int
	Minor int
	Patch int
}

func (f *FlatpakInstaller) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[FlatpakItem, FlatpakSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, f.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, f.handleInstall)
	prov.Handle(sdk.CommandUninstall, f.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, f.handleIsInstalled)
	prov.HandlePackageItemQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", f.handleRepositoryStatus)

	prov.Handle(sdk.CommandUpgrade, f.handleUpgrade)
	prov.Handle(sdk.CommandList, f.handleList)
	prov.Handle("update", f.handleUpdate)
	prov.Handle("search", f.handleSearch)
	prov.Handle("remote-add", f.handleRemoteAdd)
	prov.Handle("remote-remove", f.handleRemoteRemove)
	prov.Handle("remote-list", f.handleRemoteList)
	prov.Handle("info", f.handleInfo)
	prov.Handle("add-flathub", f.handleAddFlathub)
	prov.HandleDescribe(f.handleDescribe)
	f.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (f *FlatpakInstaller) Info() sdk.PluginInfo {
	if f.provider != nil {
		return f.provider.Info()
	}
	return f.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (f *FlatpakInstaller) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if f.provider == nil {
		f.initProvider(f.PackageManagerPlugin.Info())
	}
	return f.provider.ExecuteRequest(ctx, req, emit)
}

func (f *FlatpakInstaller) checkAvailable() error {
	if !f.IsAvailable() {
		return fmt.Errorf("flatpak is not available on this system")
	}
	return nil
}

// getFlatpakVersion detects the Flatpak version with caching.
func (f *FlatpakInstaller) getFlatpakVersion(ctx context.Context) (*FlatpakVersion, error) {
	if f.versionCached && f.flatpakVersion != nil {
		return f.flatpakVersion, nil
	}

	output, err := sdk.ExecCommandOutputWithContext(ctx, "flatpak", "--version")
	if err != nil {
		return nil, fmt.Errorf("failed to detect Flatpak version: %w", err)
	}

	versionRegex := regexp.MustCompile(`Flatpak\s+(\d+)\.(\d+)\.(\d+)`)
	matches := versionRegex.FindStringSubmatch(output)
	if len(matches) < 4 {
		versionRegex = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
		matches = versionRegex.FindStringSubmatch(output)
		if len(matches) < 4 {
			return nil, fmt.Errorf("failed to parse Flatpak version from output: %s", output)
		}
	}

	var major, minor, patch int
	_, _ = fmt.Sscanf(matches[1], "%d", &major)
	_, _ = fmt.Sscanf(matches[2], "%d", &minor)
	_, _ = fmt.Sscanf(matches[3], "%d", &patch)

	f.flatpakVersion = &FlatpakVersion{
		Major: major,
		Minor: minor,
		Patch: patch,
	}
	f.versionCached = true

	f.logger.Debug("Detected Flatpak version", "version", fmt.Sprintf("%d.%d.%d", major, minor, patch))
	return f.flatpakVersion, nil
}

// parseFlatpakCommand extracts remote and app ID from command.
func parseFlatpakCommand(command string) (remote string, appID string) {
	parts := strings.SplitN(command, " ", 2)
	if len(parts) == 2 {
		return parts[0], parts[1]
	}
	return "", command
}

// installSource returns the app ID and the remote to install it from, which is
// empty when the request names none.
func installSource(item FlatpakItem, settings FlatpakSettings, app string) (remote string, appID string) {
	remote, appID = parseFlatpakCommand(app)
	if remote != "" {
		return remote, appID
	}
	if item.Remote != "" {
		return item.Remote, appID
	}
	if r, ok := item.Options["remote"].(string); ok && r != "" {
		return r, appID
	}
	return settings.Remote, appID
}

func collectFlatpakApps(items []FlatpakItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no application ID specified")
	}
	var apps []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no application ID specified")
		}
		apps = append(apps, pkgs...)
	}
	return apps, nil
}

// handleInstall installs Flatpak applications.
func (f *FlatpakInstaller) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	apps, err := collectFlatpakApps(items)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		remote, appID := parseFlatpakCommand(app)
		if remote != "" {
			if err := f.validateRemoteName(remote); err != nil {
				return nil, fmt.Errorf("invalid remote name: %w", err)
			}
		}
		if err := f.validateAppID(appID); err != nil {
			return nil, fmt.Errorf("invalid application ID: %w", err)
		}
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: appChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Installing applications: %s\n", strings.Join(apps, ", "))

	chooser := newInstallationChooser(cc, settings)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allAlready := true
		for _, app := range item.effectivePackages() {
			remote, appID := installSource(item, settings, app)
			target, installed, err := chooser.chooseForInstall(ctx, item.Options, appID, remote)
			if err != nil {
				f.logger.Warning("Failed to check where to install %s: %v", appID, err)
			}
			if installed {
				f.logger.Printf("Application %s is already installed, skipping\n", appID)
				continue
			}
			allAlready = false

			installCmd := []string{"install", string(target), "-y", appID}
			if remote != "" {
				installCmd = []string{"install", string(target), "-y", remote, appID}
			}

			cc.Progress(item.itemID(), fmt.Sprintf("Installing %s...", appID), 50)
			f.logger.Printf("Installing %s...\n", appID)
			if err := target.change(ctx, unattendedFlatpakArgs(cc, installCmd)...); err != nil {
				return results, fmt.Errorf("failed to install %s: %w", appID, err)
			}
			chooser.changed(target)
		}

		status := sdk.StatusInstalled
		var changes []sdk.Change
		if allAlready {
			status = sdk.StatusAlreadyInstalled
		} else {
			changes = appChanges(item.effectivePackages(), "installed")
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  status,
			Changes: changes,
		})
	}

	f.logger.Success("Successfully installed applications")
	return results, nil
}

// handleUninstall removes Flatpak applications.
func (f *FlatpakInstaller) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	apps, err := collectFlatpakApps(items)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		if err := f.validateAppID(app); err != nil {
			return nil, fmt.Errorf("invalid application ID: %w", err)
		}
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: appChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Removing applications: %s\n", strings.Join(apps, ", "))

	chooser := newInstallationChooser(cc, settings)
	var touched []installation
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		removedAny := false
		for _, app := range item.effectivePackages() {
			target, installed, err := chooser.chooseForApp(ctx, item.Options, app)
			if err != nil {
				return results, fmt.Errorf("failed to check whether %s is installed: %w", app, err)
			}
			if !slices.Contains(touched, target) {
				touched = append(touched, target)
			}
			if !installed {
				f.logger.Printf("Application %s is not installed, skipping\n", app)
				continue
			}

			f.logger.Printf("Removing %s...\n", app)
			if err := target.change(ctx, unattendedFlatpakArgs(cc, []string{"uninstall", string(target), "-y", app})...); err != nil {
				return results, fmt.Errorf("failed to remove %s: %w", app, err)
			}
			chooser.changed(target)
			removedAny = true
		}
		status := sdk.StatusNotInstalled
		var changes []sdk.Change
		if removedAny {
			status = sdk.StatusRemoved
			changes = appChanges(item.effectivePackages(), "removed")
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  status,
			Changes: changes,
		})
	}

	if settings.Unused {
		var failures []error
		for _, target := range touched {
			if err := target.change(ctx, unattendedFlatpakArgs(cc, []string{"uninstall", string(target), "--unused", "-y"})...); err != nil {
				failures = append(failures, fmt.Errorf("failed to remove unused runtimes from the %s installation: %w", target.name(), err))
			}
		}
		if err := errors.Join(failures...); err != nil {
			return results, err
		}
	}

	f.logger.Success("Successfully removed applications")
	return results, nil
}

// handleUpdate updates all installed applications and runtimes.
func (f *FlatpakInstaller) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	return f.handleUpgrade(ctx, cc, items, settings)
}

func (f *FlatpakInstaller) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, item := range items {
		for _, app := range item.effectivePackages() {
			if err := f.validateAppID(app); err != nil {
				return nil, fmt.Errorf("invalid application ID: %w", err)
			}
		}
	}
	if cc.Options.DryRun {
		if len(items) == 0 {
			return []sdk.Result{{Item: "flatpak", Status: sdk.StatusPlanned}}, nil
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: appChanges(item.effectivePackages(), "upgrade"),
			})
		}
		return results, nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Println("Updating all installed applications and runtimes...")
	targets, apps, err := upgradeTargets(ctx, newInstallationChooser(cc, settings), items)
	if err != nil {
		return nil, fmt.Errorf("failed to check installed applications: %w", err)
	}
	// A failure in one installation does not keep the other from updating.
	failures := map[installation]error{}
	for _, target := range targets {
		updateArgs := append([]string{"update", string(target), "-y"}, apps[target]...)
		if err := target.change(ctx, unattendedFlatpakArgs(cc, updateArgs)...); err != nil {
			failures[target] = err
		}
	}
	var failed error
	if len(failures) > 0 {
		failed = fmt.Errorf("failed to update applications: %w", errors.Join(failures[systemInstallation], failures[userInstallation]))
	} else {
		f.logger.Success("Applications and runtimes updated successfully")
	}
	if len(items) == 0 {
		if failed != nil {
			return nil, failed
		}
		return []sdk.Result{{Item: "flatpak", Status: sdk.StatusUpgraded}}, nil
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		result := sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusUpgraded,
			Changes: appChanges(item.effectivePackages(), "upgraded"),
		}
		for target, err := range failures {
			if slices.ContainsFunc(item.effectivePackages(), func(app string) bool { return slices.Contains(apps[target], app) }) {
				result = sdk.Result{Item: result.Item, Status: sdk.StatusFailed, Error: err.Error()}
			}
		}
		results = append(results, result)
	}
	return results, failed
}

// upgradeTargets returns the installations an upgrade changes and the requested
// apps in each. An upgrade without items covers every installation in use.
func upgradeTargets(ctx context.Context, chooser *installationChooser, items []FlatpakItem) ([]installation, map[installation][]string, error) {
	if len(items) == 0 {
		targets, err := chooser.used(ctx)
		return targets, nil, err
	}
	var targets []installation
	apps := map[installation][]string{}
	for _, item := range items {
		for _, app := range item.effectivePackages() {
			target, _, err := chooser.chooseForRef(ctx, item.Options, app)
			if err != nil {
				return nil, nil, err
			}
			if !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
			apps[target] = append(apps[target], app)
		}
	}
	return targets, apps, nil
}

// handleSearch searches for applications.
func (f *FlatpakInstaller) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		terms = append(terms, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			terms = append(terms, strings.TrimSpace(item.Query))
			continue
		}
		for _, pkg := range item.effectivePackages() {
			if strings.TrimSpace(pkg) != "" {
				terms = append(terms, strings.TrimSpace(pkg))
			}
		}
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}

	searchTerm := strings.Join(terms, " ")
	if err := f.validateSearchTerm(searchTerm); err != nil {
		return nil, fmt.Errorf("invalid search term: %w", err)
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Searching for: %s\n", searchTerm)
	if err := newInstallationChooser(cc, settings).search(ctx, searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

// handleList lists installed applications.
func (f *FlatpakInstaller) handleList(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed <app-id> to check specific applications")
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}
	listArgs := []string{"list", "--app"}
	switch {
	case settings.Runtime:
		listArgs = []string{"list", "--runtime"}
	case settings.All:
		listArgs = []string{"list"}
	}
	if err := newInstallationChooser(cc, settings).show(ctx, listArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "flatpak", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks if applications are installed, returning per-item results with exit 0.
func (f *FlatpakInstaller) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	apps, err := collectFlatpakApps(items)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		if err := f.validateAppID(app); err != nil {
			return nil, fmt.Errorf("invalid application ID: %w", err)
		}
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	chooser := newInstallationChooser(cc, settings)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		var version string
		packages := item.effectivePackages()
		for _, app := range packages {
			target, installed, err := chooser.chooseForApp(ctx, item.Options, app)
			if err != nil {
				return nil, fmt.Errorf("failed to list installed applications: %w", err)
			}
			if installed {
				if len(packages) == 1 {
					version = chooser.lists[installedList{installation: target}][app]
				}
				f.logger.Success("Application %s is installed", app)
			} else {
				f.logger.ErrorMsg("Application %s is not installed", app)
				allInstalled = false
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status, Version: version,
		})
	}
	return results, nil
}

// handleInfo shows application information. It covers every app before it
// reports the ones it could not read.
func (f *FlatpakInstaller) handleInfo(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	apps, err := collectFlatpakApps(items)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		if err := f.validateAppID(app); err != nil {
			return nil, fmt.Errorf("invalid application ID: %w", err)
		}
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	chooser := newInstallationChooser(cc, settings)
	shown := 0
	var failures []error
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		result := sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled}
		var itemFailures []error
		for _, app := range item.effectivePackages() {
			f.logger.Printf("Information for: %s\n", app)
			show := runAsInvokingUser
			if target, ok := chooser.chooseForInfo(ctx, item.Options, app); ok {
				show = target.show
			}
			if err := show(ctx, "info", app); err != nil {
				itemFailures = append(itemFailures, fmt.Errorf("failed to get info for %s: %w", app, err))
				_, installed, lookupErr := chooser.chooseForRef(ctx, item.Options, app)
				if installed || lookupErr != nil || ctx.Err() != nil {
					result.Status = sdk.StatusFailed
				} else if result.Status != sdk.StatusFailed {
					result.Status = sdk.StatusNotInstalled
				}
			}
			if shown++; shown < len(apps) {
				fmt.Println("---")
			}
		}
		if err := errors.Join(itemFailures...); err != nil {
			result.Error = err.Error()
			failures = append(failures, err)
		}
		results = append(results, result)
	}
	return results, errors.Join(failures...)
}

// isFlatpakInstalled fails only when ctx ends before flatpak answers.
func (f *FlatpakInstaller) isFlatpakInstalled(ctx context.Context) (bool, error) {
	if !sdk.CommandExists("flatpak") {
		return false, nil
	}
	_, err := f.getFlatpakVersion(ctx)
	return err == nil, ctx.Err()
}

func (f *FlatpakInstaller) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []FlatpakItem, settings FlatpakSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-flatpak",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	chooser := newInstallationChooser(cc, settings)
	switch targetCommand {
	case sdk.CommandEnsureInstalled:
		if len(items) == 0 {
			installed, err := f.isFlatpakInstalled(ctx)
			if err != nil {
				return sdk.Description{}, err
			}
			if installed {
				desc.AlreadySatisfied = true
				return desc, nil
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "flatpak",
				Scope:  sdk.ScopeSystem,
				Detail: "Install Flatpak system package manager",
			})
			return desc, nil
		}
		fallthrough
	case sdk.CommandInstall:
		if _, err := collectFlatpakApps(items); err != nil {
			return sdk.Description{}, err
		}
		for _, item := range items {
			for _, app := range item.effectivePackages() {
				remote, appID := installSource(item, settings, app)
				if remote != "" {
					if err := f.validateRemoteName(remote); err != nil {
						return sdk.Description{}, fmt.Errorf("invalid remote name: %w", err)
					}
				}
				if err := f.validateAppID(appID); err != nil {
					return sdk.Description{}, fmt.Errorf("invalid application ID: %w", err)
				}
				target, _, _ := chooser.chooseForInstall(ctx, item.Options, appID, remote)
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: app,
					Scope:  target.scope(),
					Detail: fmt.Sprintf("Install Flatpak application %s", app),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		if _, err := collectFlatpakApps(items); err != nil {
			return sdk.Description{}, err
		}
		for _, item := range items {
			for _, app := range item.effectivePackages() {
				target, _, _ := chooser.chooseForApp(ctx, item.Options, app)
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: app,
					Scope:  target.scope(),
					Detail: fmt.Sprintf("Uninstall Flatpak application %s", app),
				})
			}
		}
		return desc, nil
	case sdk.CommandUpgrade, "update":
		targets, _, err := upgradeTargets(ctx, chooser, items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, target := range targets {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "flatpak",
				Scope:  target.scope(),
				Detail: "Update installed Flatpak applications and runtimes",
			})
		}
		desc.AlreadySatisfied = len(targets) == 0
		return desc, nil
	case "add-flathub":
		if len(items) != 0 {
			return sdk.Description{}, errAddFlathubArgs
		}
		chooser.fallback = systemInstallation
		target, _, _ := chooser.choose(ctx, nil, nil)
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "flathub",
			Scope:  target.scope(),
			Detail: "Add Flathub Flatpak remote",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func unattendedFlatpakArgs(cc *sdk.CommandContext, args []string) []string {
	if (cc != nil && cc.Options.Unattended) || sdk.Unattended() {
		return append([]string{args[0], "--noninteractive"}, args[1:]...)
	}
	return args
}

func appChanges(apps []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(apps))
	for _, app := range apps {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   app,
		})
	}
	return changes
}
