package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// APKItem is the per-item payload accepted by the APK plugin.
type APKItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i APKItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i APKItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// APKSettings holds provider-wide settings for APK commands.
type APKSettings struct {
	NoCache    bool   `json:"no_cache,omitempty"`
	Update     bool   `json:"update,omitempty"`
	Virtual    string `json:"virtual,omitempty"`
	Purge      bool   `json:"purge,omitempty"`
	Available  bool   `json:"available,omitempty"`
	Installed  bool   `json:"installed,omitempty"`
	Upgradable bool   `json:"upgradable,omitempty"`
	Query      string `json:"query,omitempty"`
}

// APKPlugin implements the APK package manager over protocol v2.
type APKPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[APKItem, APKSettings]
}

// NewAPKPlugin creates a new APK plugin wired for protocol v2.
func NewAPKPlugin() *APKPlugin {
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-apk",
		Version:     version,
		Description: "APK package manager support for Alpine Linux",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "apk", "alpine", "linux"},
		Provides:    []string{"apk"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure packages are installed using APK",
				Usage:       "Install any requested packages not already present on the system",
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using APK",
				Usage:       "Install one or more packages with dependency resolution",
				Flags: map[string]string{
					"no-cache": "Do not use cached packages",
					"update":   "Update repositories before installing",
					"virtual":  "Create a virtual package",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using APK",
				Usage:       "Remove one or more packages from the system",
				Flags: map[string]string{
					"purge": "Remove configuration files as well",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if packages are installed",
				Usage:       "Report per-item installed or not_installed status",
			},
			{
				Name:        "update",
				Description: "Update package repositories",
				Usage:       "Download package information from all configured repositories",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed packages",
				Usage:       "Upgrade the named packages or all installed packages if no names are given",
				Flags: map[string]string{
					"available": "Match all installed packages to available versions. Cannot be used with package names.",
				},
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages or available packages",
				Flags: map[string]string{
					"installed":  "List only installed packages",
					"available":  "List available packages",
					"upgradable": "List upgradable packages",
				},
			},
			{
				Name:        "info",
				Description: "Show package information",
				Usage:       "Display detailed information about a package",
			},
		},
	}

	plugin := &APKPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "apk"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *APKPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[APKItem, APKSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageQuery(sdk.CommandDependents, "List installed reverse dependencies", getApkDependents)

	prov.Handle("update", p.handleUpdate)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.Handle("info", p.handleInfo)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *APKPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *APKPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectAPKPackages(items []APKItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	seen := make(map[string]bool)
	var packages []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("invalid package name: %q", item.ID)
		}
		for _, pkg := range pkgs {
			if strings.TrimSpace(pkg) == "" || strings.HasPrefix(pkg, "-") {
				return nil, fmt.Errorf("invalid package name: %q", pkg)
			}
			if !seen[pkg] {
				seen[pkg] = true
				packages = append(packages, pkg)
			}
		}
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	return packages, nil
}

func apkPackageChanges(packages []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(packages))
	for _, pkg := range packages {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   pkg,
		})
	}
	return changes
}

func (p *APKPlugin) isPackageInstalled(ctx context.Context, pkg string) (bool, error) {
	_, installed, err := apkInstalledInfo(ctx, pkg)
	return installed, err
}

func (p *APKPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []APKItem, settings APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectAPKPackages(items); err != nil {
		return nil, err
	}

	var alreadyInstalled []sdk.Result
	var toInstall []APKItem
	for _, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			installed, err := p.isPackageInstalled(ctx, pkg)
			if err != nil {
				return nil, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			if !installed {
				allPresent = false
				break
			}
		}
		if allPresent {
			alreadyInstalled = append(alreadyInstalled, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusAlreadyInstalled,
			})
		} else {
			toInstall = append(toInstall, item)
		}
	}

	if len(toInstall) == 0 {
		return alreadyInstalled, nil
	}

	installedResults, err := p.handleInstall(ctx, cc, toInstall, settings)
	return append(alreadyInstalled, installedResults...), err
}

func (p *APKPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []APKItem, settings APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectAPKPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: apkPackageChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	var cmdArgs []string
	if cc.Options.Offline {
		cmdArgs = []string{"--no-interactive", "--no-network", "add"}
	} else {
		// Refresh repositories first. A failed refresh is a warning only: the
		// following `apk add --no-cache` fetches the repository indexes itself,
		// so a transient refresh failure can still recover. If it cannot, apk add
		// fails and that unrecovered error is returned.
		fmt.Println("Updating package repositories...")
		if err := sdk.ExecCommandWithContext(ctx, true, "apk", "update"); err != nil {
			fmt.Printf("Warning: failed to update repositories (continuing; apk add --no-cache refreshes indexes itself): %v\n", err)
		}

		cmdArgs = []string{"--no-interactive", "add", "--no-cache"}
	}
	if settings.Virtual != "" {
		cmdArgs = append(cmdArgs, "--virtual", settings.Virtual)
	}
	cmdArgs = append(cmdArgs, packages...)
	if err := sdk.ExecCommandWithContext(ctx, true, "apk", cmdArgs...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: apkPackageChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *APKPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []APKItem, settings APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectAPKPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: apkPackageChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 20)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	cmdArgs := []string{"--no-interactive", "del"}
	if settings.Purge {
		cmdArgs = append(cmdArgs, "--purge")
	}
	cmdArgs = append(cmdArgs, packages...)
	if err := sdk.ExecCommandWithContext(ctx, true, "apk", cmdArgs...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: apkPackageChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *APKPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []APKItem, _ APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectAPKPackages(items); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		for _, pkg := range item.effectivePackages() {
			installed, err := p.isPackageInstalled(ctx, pkg)
			if err != nil {
				return results, err
			}
			if !installed {
				allInstalled = false
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}

var errUpdateArgs = errors.New("update takes no arguments; it refreshes every repository index, use upgrade to upgrade packages")

func (p *APKPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []APKItem, _ APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, errUpdateArgs
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "apk", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	fmt.Println("Updating package repositories...")
	if err := sdk.ExecCommandWithContext(ctx, true, "apk", "update"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "apk", Status: sdk.StatusUpgraded}}, nil
}

func namedUpgradePackages(items []APKItem, settings APKSettings) ([]string, error) {
	packages, err := collectAPKPackages(items)
	if err != nil {
		return nil, err
	}
	if settings.Available {
		return nil, fmt.Errorf("cannot use --available with package names because apk would upgrade every package")
	}
	return packages, nil
}

func (p *APKPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []APKItem, settings APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		packages, err := namedUpgradePackages(items, settings)
		if err != nil {
			return nil, err
		}
		if cc.Options.DryRun {
			results := make([]sdk.Result, 0, len(items))
			for _, item := range items {
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusPlanned,
					Changes: apkPackageChanges(item.effectivePackages(), "upgrade"),
				})
			}
			return results, nil
		}
		return upgradeNamedAPKPackages(ctx, items, packages, cc.Options.Offline)
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "apk", Status: sdk.StatusPlanned}}, nil
	}
	if err := runAPKUpgrade(ctx, cc.Options.Offline, settings.Available, nil); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "apk", Status: sdk.StatusUpgraded}}, nil
}

func runAPKUpgrade(ctx context.Context, offline, available bool, names []string) error {
	fmt.Println("Upgrading installed packages...")

	var cmdArgs []string
	if offline {
		cmdArgs = []string{"--no-interactive", "--no-network", "upgrade"}
	} else {
		if err := sdk.ExecCommandWithContext(ctx, true, "apk", "update"); err != nil {
			return fmt.Errorf("failed to update repositories: %w", err)
		}

		cmdArgs = []string{"--no-interactive", "upgrade"}
	}
	if available {
		cmdArgs = append(cmdArgs, "--available")
	}
	return sdk.ExecCommandWithContext(ctx, true, "apk", append(cmdArgs, names...)...)
}

func (p *APKPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []APKItem, settings APKSettings) ([]sdk.Result, error) {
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
	fmt.Printf("Searching for: %s\n", searchTerm)

	if err := sdk.ExecCommandWithContext(ctx, false, "apk", "search", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *APKPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []APKItem, settings APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmdArgs := []string{"list"}
	switch {
	case settings.Available:
		cmdArgs = append(cmdArgs, "--available")
	case settings.Upgradable:
		cmdArgs = append(cmdArgs, "--upgradable")
	case settings.Installed || len(items) == 0:
		cmdArgs = append(cmdArgs, "--installed")
	}
	for _, item := range items {
		cmdArgs = append(cmdArgs, item.effectivePackages()...)
	}
	if err := sdk.ExecCommandWithContext(ctx, false, "apk", cmdArgs...); err != nil {
		return nil, err
	}
	return cc.ItemResults("apk", sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *APKPlugin) handleInfo(ctx context.Context, _ *sdk.CommandContext, items []APKItem, _ APKSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectAPKPackages(items); err != nil {
		return nil, fmt.Errorf("no package specified")
	}

	// Query every package so one failure does not hide information for the
	// rest, then report every failure. Native errors stay wrapped so callers
	// can inspect the exit status.
	var failures []error
	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		if i > 0 {
			fmt.Println("---")
		}
		status, err := showAPKPackages(ctx, item.effectivePackages())
		result := sdk.Result{Item: item.itemID(), Status: status}
		if err != nil {
			result.Error = err.Error()
			failures = append(failures, err)
		}
		results = append(results, result)
	}

	return results, errors.Join(failures...)
}

// showAPKPackages prints the packages of one item and returns whether they are
// installed. apk also shows a package that is only available.
func showAPKPackages(ctx context.Context, packages []string) (sdk.ResultStatus, error) {
	status := sdk.StatusInstalled
	var failures []error
	for _, pkg := range packages {
		fmt.Printf("Package information for: %s\n", pkg)
		showErr := sdk.ExecCommandWithContext(ctx, false, "apk", "info", pkg)
		if showErr != nil {
			failures = append(failures, fmt.Errorf("failed to get info for %s: %w", pkg, showErr))
		}
		_, installed, err := apkInstalledInfo(ctx, pkg)
		if err != nil {
			failures = append(failures, fmt.Errorf("failed to check whether %s is installed: %w", pkg, err))
		}
		switch {
		case err != nil || (installed && showErr != nil):
			status = sdk.StatusFailed
		case !installed && status != sdk.StatusFailed:
			status = sdk.StatusNotInstalled
		}
	}
	return status, errors.Join(failures...)
}

func (p *APKPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []APKItem, settings APKSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-apk",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectAPKPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install APK package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectAPKPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove APK package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) > 0 {
			pkgs, err := namedUpgradePackages(items, settings)
			if err != nil {
				return sdk.Description{}, err
			}
			for _, pkg := range pkgs {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Upgrade APK package %s", pkg),
				})
			}
			return desc, nil
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "apk",
			Scope:  sdk.ScopeSystem,
			Detail: "Upgrade installed APK packages",
		})
		return desc, nil
	case "update":
		if len(items) > 0 {
			return sdk.Description{}, errUpdateArgs
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "apk",
			Scope:  sdk.ScopeSystem,
			Detail: "Update APK repository indexes",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func main() {
	sdk.Serve(NewAPKPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
