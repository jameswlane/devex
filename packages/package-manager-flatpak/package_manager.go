package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// FlatpakItem is the per-item payload accepted by the Flatpak plugin.
type FlatpakItem struct {
	sdk.PackagesItem
	Remote string `json:"remote,omitempty"`
	Name   string `json:"name,omitempty"`
	URL    string `json:"url,omitempty"`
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
	URL         string `json:"url,omitempty"`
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
	prov.HandlePackageQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", repositoryStatus)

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
func (f *FlatpakInstaller) getFlatpakVersion() (*FlatpakVersion, error) {
	if f.versionCached && f.flatpakVersion != nil {
		return f.flatpakVersion, nil
	}

	output, err := sdk.ExecCommandOutputWithContext(context.Background(), "flatpak", "--version")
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

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allAlready := true
		for _, app := range item.effectivePackages() {
			remote, appID := parseFlatpakCommand(app)
			if remote == "" {
				if item.Remote != "" {
					remote = item.Remote
				} else if r, ok := item.Options["remote"].(string); ok && r != "" {
					remote = r
				} else if settings.Remote != "" {
					remote = settings.Remote
				}
			}

			// Under sudo, a user-scope install checks the invoking user's apps.
			scopeFlag, useSudo, resolved := "", true, false
			if switchToInvokingUser() {
				scopeFlag, useSudo = f.resolveInstallScope(ctx, cc, item, settings)
				resolved = true
			}
			if installed, _ := f.isAppInstalledFor(ctx, appID, useSudo); installed {
				f.logger.Printf("Application %s is already installed, skipping\n", appID)
				continue
			}
			allAlready = false

			if !resolved {
				scopeFlag, useSudo = f.resolveInstallScope(ctx, cc, item, settings)
			}
			installCmd := []string{"install", scopeFlag, "-y", appID}
			if remote != "" {
				installCmd = []string{"install", scopeFlag, "-y", remote, appID}
			}

			cc.Progress(item.itemID(), fmt.Sprintf("Installing %s...", appID), 50)
			f.logger.Printf("Installing %s...\n", appID)
			if err := execScopedFlatpak(ctx, useSudo, unattendedFlatpakArgs(cc, installCmd)...); err != nil {
				return results, fmt.Errorf("failed to install %s: %w", appID, err)
			}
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

func (f *FlatpakInstaller) resolveInstallScope(ctx context.Context, cc *sdk.CommandContext, item FlatpakItem, settings FlatpakSettings) (string, bool) {
	if cc != nil && cc.Options.Scope == "user" {
		return "--user", false
	}
	if cc != nil && cc.Options.Scope == "system" {
		return "--system", true
	}
	if b, ok := item.Options["user"].(bool); ok && b {
		return "--user", false
	}
	if b, ok := item.Options["system"].(bool); ok && b {
		return "--system", true
	}
	if settings.User {
		return "--user", false
	}
	if settings.System {
		return "--system", true
	}
	return f.installScope(ctx)
}

// installScope picks the installation for installs: the one add-flathub set up.
// That is the system installation, elevated, unless only the user installation
// has Flathub (add-flathub --user).
func (f *FlatpakInstaller) installScope(ctx context.Context) (string, bool) {
	system, err := sdk.ExecCommandOutputWithContext(ctx, "flatpak", "remote-list", "--system", "--columns=name")
	if err != nil || hasRemoteName(system, "flathub") {
		return "--system", true
	}
	user, err := scopedFlatpakOutput(ctx, false, "remote-list", "--user", "--columns=name")
	if err == nil && hasRemoteName(user, "flathub") {
		return "--user", false
	}
	return "--system", true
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

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		removedAny := false
		for _, app := range item.effectivePackages() {
			if installed, _ := f.isAppInstalled(ctx, app); !installed {
				f.logger.Printf("Application %s is not installed, skipping\n", app)
				continue
			}

			f.logger.Printf("Removing %s...\n", app)
			if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", unattendedFlatpakArgs(cc, []string{"uninstall", "-y", app})...); err != nil {
				return results, fmt.Errorf("failed to remove %s: %w", app, err)
			}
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
		_ = sdk.ExecCommandWithContext(ctx, false, "flatpak", unattendedFlatpakArgs(cc, []string{"uninstall", "--unused", "-y"})...)
	}

	f.logger.Success("Successfully removed applications")
	return results, nil
}

// handleUpdate updates all installed applications and runtimes.
func (f *FlatpakInstaller) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	return f.handleUpgrade(ctx, cc, items, settings)
}

func (f *FlatpakInstaller) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, _ FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var apps []string
	for _, item := range items {
		for _, app := range item.effectivePackages() {
			if err := f.validateAppID(app); err != nil {
				return nil, fmt.Errorf("invalid application ID: %w", err)
			}
			apps = append(apps, app)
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
	updateArgs := append([]string{"update", "-y"}, apps...)
	if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", unattendedFlatpakArgs(cc, updateArgs)...); err != nil {
		return nil, fmt.Errorf("failed to update applications: %w", err)
	}

	f.logger.Success("Applications and runtimes updated successfully")
	if len(items) == 0 {
		return []sdk.Result{{Item: "flatpak", Status: sdk.StatusUpgraded}}, nil
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusUpgraded,
			Changes: appChanges(item.effectivePackages(), "upgraded"),
		})
	}
	return results, nil
}

// handleSearch searches for applications.
func (f *FlatpakInstaller) handleSearch(ctx context.Context, _ *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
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
	if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", "search", searchTerm); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: searchTerm, Status: sdk.StatusInstalled}}, nil
}

// handleList lists installed applications.
func (f *FlatpakInstaller) handleList(ctx context.Context, _ *sdk.CommandContext, _ []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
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
	if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", listArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "flatpak", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks if applications are installed, returning per-item results with exit 0.
func (f *FlatpakInstaller) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []FlatpakItem, _ FlatpakSettings) ([]sdk.Result, error) {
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

	// Query IDs and versions together. Matching display text by substring
	// can report a different application with the same ID prefix as installed.
	output, err := scopedFlatpakOutput(ctx, true, "list", "--app", "--columns=application,version")
	if err != nil {
		return nil, fmt.Errorf("failed to list installed applications: %w", err)
	}
	versions := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		id, version, _ := strings.Cut(line, "\t")
		id = strings.TrimSpace(id)
		if id != "" {
			versions[id] = strings.TrimSpace(version)
		}
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		var version string
		packages := item.effectivePackages()
		for _, app := range packages {
			if v, installed := versions[app]; installed {
				if len(packages) == 1 {
					version = v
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

// handleInfo shows application information.
func (f *FlatpakInstaller) handleInfo(ctx context.Context, _ *sdk.CommandContext, items []FlatpakItem, _ FlatpakSettings) ([]sdk.Result, error) {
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

	for i, app := range apps {
		f.logger.Printf("Information for: %s\n", app)
		if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", "info", app); err != nil {
			f.logger.ErrorMsg("Failed to get info for %s: %v", app, err)
		}
		if i < len(apps)-1 {
			fmt.Println("---")
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
	}
	return results, nil
}

func (f *FlatpakInstaller) isFlatpakInstalled() bool {
	if !sdk.CommandExists("flatpak") {
		return false
	}
	_, err := f.getFlatpakVersion()
	return err == nil
}

func (f *FlatpakInstaller) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []FlatpakItem, settings FlatpakSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-flatpak",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	scope := sdk.ScopeSystem
	if (cc != nil && cc.Options.Scope == "user") || settings.User {
		scope = sdk.ScopeUser
	}
	switch targetCommand {
	case sdk.CommandEnsureInstalled:
		if len(items) == 0 {
			if f.isFlatpakInstalled() {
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
			_, useSudo := f.resolveInstallScope(ctx, cc, item, settings)
			itemScope := sdk.ScopeUser
			if useSudo {
				itemScope = sdk.ScopeSystem
			}
			for _, app := range item.effectivePackages() {
				remote, appID := parseFlatpakCommand(app)
				if remote != "" {
					if err := f.validateRemoteName(remote); err != nil {
						return sdk.Description{}, fmt.Errorf("invalid remote name: %w", err)
					}
				}
				if err := f.validateAppID(appID); err != nil {
					return sdk.Description{}, fmt.Errorf("invalid application ID: %w", err)
				}
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: app,
					Scope:  itemScope,
					Detail: fmt.Sprintf("Install Flatpak application %s", app),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		apps, err := collectFlatpakApps(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, app := range apps {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: app,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Uninstall Flatpak application %s", app),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade, "update":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "flatpak",
			Scope:  sdk.ScopeUser,
			Detail: "Update installed Flatpak applications and runtimes",
		})
		return desc, nil
	case "add-flathub":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "flathub",
			Scope:  scope,
			Detail: "Add Flathub Flatpak remote",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// isAppInstalled checks if a Flatpak application is installed.
func (f *FlatpakInstaller) isAppInstalled(ctx context.Context, appID string) (bool, error) {
	return f.isAppInstalledFor(ctx, appID, true)
}

// isAppInstalledFor checks as this process, or for user scope as the invoking
// user, so a sudo --user install does not see root's user installation.
func (f *FlatpakInstaller) isAppInstalledFor(ctx context.Context, appID string, system bool) (bool, error) {
	output, err := scopedFlatpakOutput(ctx, system, "list", "--app")
	if err != nil {
		return false, err
	}
	return strings.Contains(output, appID), nil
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
