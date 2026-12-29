package main

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// XbpsItem is the per-item payload accepted by the XBPS plugin.
type XbpsItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i XbpsItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i XbpsItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// XbpsSettings holds provider-wide settings for XBPS commands.
type XbpsSettings struct {
	Query string `json:"query,omitempty"`
}

// XbpsPlugin implements the XBPS package manager over protocol v2.
type XbpsPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[XbpsItem, XbpsSettings]
}

// NewXbpsPlugin creates a new XBPS plugin wired for protocol v2.
func NewXbpsPlugin() *XbpsPlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-xbps",
		Version:     version,
		Description: "XBPS package manager for Void Linux",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"xbps", "void", "linux"},
		Provides:    []string{"xbps"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed using XBPS", Usage: "Install requested packages not already present (xbps-install --yes)", Privilege: system},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages", Privilege: system},
			{Name: sdk.CommandIsInstalled, Description: "Check whether every package is installed", Privilege: user},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using XBPS",
				Usage:       "Install one or more packages with dependency resolution (xbps-install --yes)",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using XBPS",
				Usage:       "Remove one or more packages from the system (xbps-remove --yes)",
				Privilege:   system,
			},
			{
				Name:        "update",
				Description: "Update package repositories",
				Usage:       "Synchronize remote repository index files (xbps-install --sync)",
				Privilege:   system,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search repository packages by name or description (xbps-query -R --search)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages (xbps-query --list-pkgs)",
				Privilege:   user,
			},
		},
	}

	plugin := &XbpsPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "xbps-install"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *XbpsPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[XbpsItem, XbpsSettings](info)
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
func (p *XbpsPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *XbpsPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectXbpsPackages(items []XbpsItem) ([]string, error) {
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

func xbpsChanges(packages []string, action string) []sdk.Change {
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

// Native commands follow xbps-install(1), xbps-remove(1) and xbps-query(1):
// `--yes` (-y) answers most questions but never accepts a new repository
// signing key (import it beforehand), `--sync` (-S) refreshes repository
// indexes, and `--update` (-u) upgrades installed packages, so upgrade is the
// documented `xbps-install -yu`. Installing and removing use separate tools
// (xbps-install / xbps-remove). Queries (`xbps-query -R --search`, `--list-pkgs`)
// are read-only and run without sudo.
func (p *XbpsPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, settings XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectXbpsPackages(items)
	if err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx, packages)
	if err != nil {
		return nil, err
	}
	var alreadyInstalled []sdk.Result
	var toInstall []XbpsItem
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

func (p *XbpsPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectXbpsPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: xbpsChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, "xbps-install", append([]string{"--yes"}, packages...)...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: xbpsChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *XbpsPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectXbpsPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: xbpsChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, "xbps-remove", append([]string{"--yes"}, packages...)...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: xbpsChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *XbpsPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		packages, err := collectXbpsPackages(items)
		if err != nil {
			return nil, err
		}
		if cc.Options.DryRun {
			results := make([]sdk.Result, 0, len(items))
			for _, item := range items {
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusPlanned,
					Changes: xbpsChanges(item.effectivePackages(), "upgrade"),
				})
			}
			return results, nil
		}
		if err := p.run(ctx, cc.Request, "xbps-install", append([]string{"--yes", "--update"}, packages...)...); err != nil {
			return nil, err
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusUpgraded,
				Changes: xbpsChanges(item.effectivePackages(), "upgraded"),
			})
		}
		return results, nil
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "xbps", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.run(ctx, cc.Request, "xbps-install", "--yes", "--update"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "xbps", Status: sdk.StatusUpgraded}}, nil
}

func (p *XbpsPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it synchronizes every repository index")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "xbps", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	fmt.Println("Updating package repositories...")
	if err := p.run(ctx, cc.Request, "xbps-install", "--sync"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "xbps", Status: sdk.StatusUpgraded}}, nil
}

func (p *XbpsPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, settings XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	searchTerm, err := searchPhrase(items, settings)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Searching for: %s\n", searchTerm)

	// -R enables repository mode; --repository would consume the next argument as a URL.
	if err := p.run(ctx, cc.Request, "xbps-query", "-R", "--search", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *XbpsPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []XbpsItem, _ XbpsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, cc.Request, "xbps-query", "--list-pkgs"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "xbps", Status: sdk.StatusInstalled}}, nil
}

func (p *XbpsPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []XbpsItem, _ XbpsSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-xbps",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectXbpsPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install XBPS package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectXbpsPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove XBPS package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "xbps",
				Scope:  sdk.ScopeSystem,
				Detail: "Upgrade all XBPS packages",
			})
			return desc, nil
		}
		pkgs, err := collectXbpsPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Upgrade XBPS package %s", pkg),
			})
		}
		return desc, nil
	case "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it synchronizes every repository index")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "xbps",
			Scope:  sdk.ScopeSystem,
			Detail: "Synchronize XBPS repository indexes",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes an XBPS tool with the privilege advertised for req.
func (p *XbpsPlugin) run(ctx context.Context, req sdk.Request, name string, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	if !sdk.CommandExists(name) {
		return fmt.Errorf("%s is not available on this system; this plugin requires Void Linux XBPS", name)
	}
	err := sdk.ExecOperationWithContext(ctx, *privilege, name, args...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func searchPhrase(items []XbpsItem, settings XbpsSettings) (string, error) {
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
	sdk.Serve(NewXbpsPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
