package main

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// EopkgItem is the per-item payload accepted by the Eopkg plugin.
type EopkgItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i EopkgItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i EopkgItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// EopkgSettings holds provider-wide settings for Eopkg commands.
type EopkgSettings struct {
	Query string `json:"query,omitempty"`
}

// EopkgPlugin implements the Eopkg package manager over protocol v2.
type EopkgPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[EopkgItem, EopkgSettings]
}

// NewEopkgPlugin creates a new Eopkg plugin wired for protocol v2.
func NewEopkgPlugin() *EopkgPlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-eopkg",
		Version:     version,
		Description: "Eopkg package manager for Solus",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"eopkg", "solus", "linux"},
		Provides:    []string{"eopkg"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed using Eopkg", Usage: "Install requested packages not already present (eopkg install --yes-all)", Privilege: system},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages", Privilege: system},
			{Name: sdk.CommandIsInstalled, Description: "Check whether every package is installed", Privilege: user},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using Eopkg",
				Usage:       "Install one or more packages with dependency resolution (eopkg install --yes-all)",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using Eopkg",
				Usage:       "Remove one or more packages from the system (eopkg remove --yes-all)",
				Privilege:   system,
			},
			{
				Name:        "update",
				Description: "Update package repositories",
				Usage:       "Refresh all repository indexes (eopkg update-repo)",
				Privilege:   system,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages (eopkg list-installed)",
				Privilege:   user,
			},
		},
	}

	plugin := &EopkgPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "eopkg"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *EopkgPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[EopkgItem, EopkgSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *EopkgPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *EopkgPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectEopkgPackages(items []EopkgItem) ([]string, error) {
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

func eopkgChanges(packages []string, action string) []sdk.Change {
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

// Native commands follow eopkg(1): `install`, `remove` and `upgrade` take
// `--yes-all` (-y, "assume yes in all yes/no queries") so they never prompt;
// `update-repo` refreshes repository indexes; `search` and `list-installed`
// are read-only and run without sudo.
func (p *EopkgPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, settings EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectEopkgPackages(items); err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx)
	if err != nil {
		return nil, err
	}
	var alreadyInstalled []sdk.Result
	var toInstall []EopkgItem
	for _, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			if !installed[pkg] {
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

func (p *EopkgPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, _ EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectEopkgPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: eopkgChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, append([]string{"install", "--yes-all"}, packages...)...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: eopkgChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *EopkgPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, _ EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectEopkgPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: eopkgChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, append([]string{"remove", "--yes-all"}, packages...)...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: eopkgChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *EopkgPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, _ EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		packages, err := collectEopkgPackages(items)
		if err != nil {
			return nil, err
		}
		if cc.Options.DryRun {
			results := make([]sdk.Result, 0, len(items))
			for _, item := range items {
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusPlanned,
					Changes: eopkgChanges(item.effectivePackages(), "upgrade"),
				})
			}
			return results, nil
		}
		if err := p.run(ctx, cc.Request, append([]string{"upgrade", "--yes-all"}, packages...)...); err != nil {
			return nil, err
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusUpgraded,
				Changes: eopkgChanges(item.effectivePackages(), "upgraded"),
			})
		}
		return results, nil
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "eopkg", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.run(ctx, cc.Request, "upgrade", "--yes-all"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "eopkg", Status: sdk.StatusUpgraded}}, nil
}

func (p *EopkgPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, _ EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes every repository index")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "eopkg", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	fmt.Println("Updating package repositories...")
	if err := p.run(ctx, cc.Request, "update-repo"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "eopkg", Status: sdk.StatusUpgraded}}, nil
}

func (p *EopkgPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, settings EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	searchTerm, err := searchPhrase(items, settings)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Searching for: %s\n", searchTerm)

	if err := p.run(ctx, cc.Request, "search", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *EopkgPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []EopkgItem, _ EopkgSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, cc.Request, "list-installed"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "eopkg", Status: sdk.StatusInstalled}}, nil
}

func (p *EopkgPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []EopkgItem, _ EopkgSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-eopkg",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectEopkgPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install Eopkg package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectEopkgPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove Eopkg package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "eopkg",
				Scope:  sdk.ScopeSystem,
				Detail: "Upgrade all Eopkg packages",
			})
			return desc, nil
		}
		pkgs, err := collectEopkgPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Upgrade Eopkg package %s", pkg),
			})
		}
		return desc, nil
	case "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it refreshes every repository index")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "eopkg",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh Eopkg repository indexes",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes eopkg with the privilege advertised for req.
func (p *EopkgPlugin) run(ctx context.Context, req sdk.Request, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	if !p.IsAvailable() {
		return fmt.Errorf("eopkg is not available on this system; this plugin requires Solus")
	}
	err := sdk.ExecOperationWithContext(ctx, *privilege, "eopkg", args...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func searchPhrase(items []EopkgItem, settings EopkgSettings) (string, error) {
	var parts []string
	if strings.TrimSpace(settings.Query) != "" {
		parts = append(parts, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			parts = append(parts, strings.TrimSpace(item.Query))
			continue
		}
		for _, pkg := range item.effectivePackages() {
			if strings.TrimSpace(pkg) != "" {
				parts = append(parts, strings.TrimSpace(pkg))
			}
		}
	}
	searchTerm := strings.TrimSpace(strings.Join(parts, " "))
	if searchTerm == "" {
		return "", fmt.Errorf("no search term specified")
	}
	if strings.HasPrefix(searchTerm, "-") {
		return "", fmt.Errorf("search term must not start with '-'")
	}
	return searchTerm, nil
}

func main() {
	sdk.Serve(NewEopkgPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
