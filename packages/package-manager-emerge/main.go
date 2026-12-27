package main

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// EmergeItem is the per-item payload accepted by the Emerge plugin.
type EmergeItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i EmergeItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i EmergeItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// EmergeSettings holds provider-wide settings for Emerge commands.
type EmergeSettings struct {
	Query string `json:"query,omitempty"`
}

// EmergePlugin implements the Emerge package manager over protocol v2.
type EmergePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[EmergeItem, EmergeSettings]
}

// NewEmergePlugin creates a new Emerge plugin wired for protocol v2.
func NewEmergePlugin() *EmergePlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-emerge",
		Version:     version,
		Description: "Portage package manager for Gentoo",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"emerge", "portage", "gentoo", "linux"},
		Provides:    []string{"emerge"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed using Emerge", Usage: "Install requested packages not already present (emerge --ask=n)", Privilege: system},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages", Privilege: system},
			{Name: sdk.CommandIsInstalled, Description: "Check whether every package is installed", Privilege: user},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using Emerge",
				Usage:       "Install one or more packages with dependency resolution (emerge --ask=n)",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using Emerge",
				Usage:       "Remove packages that nothing else depends on (emerge --ask=n --depclean)",
				Privilege:   system,
			},
			{
				Name:        "update",
				Description: "Update package repositories",
				Usage:       "Synchronize Portage repositories (emerge --ask=n --sync)",
				Privilege:   system,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description (emerge --searchdesc)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed packages",
				Usage:       "List installed packages using portageq match / with an empty atom",
				Privilege:   user,
			},
		},
	}

	plugin := &EmergePlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "emerge"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *EmergePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[EmergeItem, EmergeSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageQuery(sdk.CommandDependents, "List installed reverse dependencies", getEmergeDependents)

	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *EmergePlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *EmergePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectEmergePackages(items []EmergeItem) ([]string, error) {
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

func emergeChanges(packages []string, action string) []sdk.Change {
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

// Native commands follow emerge(1) and portageq(1):
//   - `--ask=n` (explicitly non-interactive; `--ask` would prompt) on every
//     mutation, so unattended runs never wait for confirmation.
//   - uninstall uses `--depclean <atoms>`, the supported way to uninstall; it
//     refuses packages other installed packages depend on.
//   - update is `--sync` (repository synchronization); upgrade is
//     `--update --deep --newuse @world`, the Gentoo handbook upgrade command.
//   - installed queries use `portageq match / <atom>`, an installed-package
//     lookup that needs no root.
func (p *EmergePlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []EmergeItem, settings EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectEmergePackages(items)
	if err != nil {
		return nil, err
	}
	installed, err := p.queryInstalled(ctx, packages)
	if err != nil {
		return nil, err
	}

	var alreadyInstalled []sdk.Result
	var toInstall []EmergeItem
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

func (p *EmergePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []EmergeItem, _ EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectEmergePackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: emergeChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, append([]string{"--ask=n"}, packages...)...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: emergeChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *EmergePlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []EmergeItem, _ EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectEmergePackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: emergeChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, append([]string{"--ask=n", "--depclean"}, packages...)...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: emergeChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *EmergePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []EmergeItem, _ EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("upgrade takes no arguments")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "emerge", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.run(ctx, cc.Request, "--ask=n", "--update", "--deep", "--newuse", "@world"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "emerge", Status: sdk.StatusUpgraded}}, nil
}

func (p *EmergePlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []EmergeItem, _ EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it synchronizes all Portage repositories")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "emerge", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	fmt.Println("Updating package repositories...")
	if err := p.run(ctx, cc.Request, "--ask=n", "--sync"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "emerge", Status: sdk.StatusUpgraded}}, nil
}

func (p *EmergePlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []EmergeItem, settings EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	searchTerm, err := searchPhrase(items, settings)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Searching for: %s\n", searchTerm)

	if err := p.run(ctx, cc.Request, "--searchdesc", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *EmergePlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []EmergeItem, _ EmergeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "portageq", "match", "/", ""); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "emerge", Status: sdk.StatusInstalled}}, nil
}

func (p *EmergePlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []EmergeItem, _ EmergeSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-emerge",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectEmergePackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install Portage package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectEmergePackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Depclean Portage package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("upgrade takes no arguments")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "@world",
			Scope:  sdk.ScopeSystem,
			Detail: "Upgrade @world with emerge --ask=n --update --deep --newuse",
		})
		return desc, nil
	case "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it synchronizes all Portage repositories")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "emerge",
			Scope:  sdk.ScopeSystem,
			Detail: "Synchronize Portage repositories",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes emerge with the privilege advertised for req.
func (p *EmergePlugin) run(ctx context.Context, req sdk.Request, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	if !p.IsAvailable() {
		return fmt.Errorf("emerge is not available on this system; install sys-apps/portage")
	}
	err := sdk.ExecOperationWithContext(ctx, *privilege, "emerge", args...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func searchPhrase(items []EmergeItem, settings EmergeSettings) (string, error) {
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
	sdk.Serve(NewEmergePlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
