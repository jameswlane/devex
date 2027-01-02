package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

var errRPMFile = errors.New("use the rpm plugin to verify and install RPM files and URLs")

var version = "dev" // Set by goreleaser

// ZypperPlugin implements the Zypper package manager over protocol v2.
type ZypperPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[ZypperItem, ZypperSettings]
}

// NewZypperPlugin creates a new Zypper plugin wired for protocol v2.
func NewZypperPlugin() *ZypperPlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-zypper",
		Version:     version,
		Description: "Zypper package manager for openSUSE",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"zypper", "opensuse", "suse", "linux"},
		Provides:    []string{"zypper"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure packages or patterns are installed using Zypper",
				Usage:       "Install any requested packages or patterns not already present",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed packages",
				Usage:       "Upgrade all or the named installed packages (zypper --non-interactive update)",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages or patterns using Zypper",
				Usage:       "Install packages, or patterns with type=pattern (zypper --non-interactive install --type <type>)",
				Privilege:   system,
				Flags: map[string]string{
					"type": "Resolvable type: package (default) or pattern",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages or patterns using Zypper",
				Usage:       "Remove packages, or patterns with type=pattern (zypper --non-interactive remove --type <type>)",
				Privilege:   system,
				Flags: map[string]string{
					"type": "Resolvable type: package (default) or pattern",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether all requested packages or patterns are installed",
				Usage:       "Report per-item installed or not_installed status for packages or patterns",
				Privilege:   user,
				Flags: map[string]string{
					"type": "Resolvable type: package (default) or pattern",
				},
			},
			{
				Name:        sdk.CommandRepositoryStatus,
				Description: "Check package origin and repository status",
				Privilege:   user,
				Flags: map[string]string{
					"type": "Resolvable type: package (default) or pattern",
				},
			},
			{
				Name:        "update",
				Description: "Update package repositories",
				Usage:       "Refresh repository metadata without upgrading packages (zypper --non-interactive refresh)",
				Privilege:   system,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description (zypper search --search-descriptions)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages (zypper search --installed-only)",
				Privilege:   user,
			},
		},
	}

	plugin := &ZypperPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "zypper"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *ZypperPlugin) initProvider(info sdk.PluginInfo) {
	info.Commands = append(info.Commands, sdk.PluginCommand{Name: sdk.CommandAutoremove, Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Description: "Remove orphaned packages"})
	prov := sdk.NewProvider[ZypperItem, ZypperSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandAutoremove, handleAutoremove)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageItemQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", handleRepositoryStatus)
	prov.HandlePackageQuery(sdk.CommandSecurityUpdates, "Check for security updates", byName(securityUpdates))
	prov.HandlePackageQuery(sdk.CommandPackageInfo, "Read installed package information", byName(rpm.PackageInfo))
	prov.HandlePackageQuery(sdk.CommandDependents, "List installed reverse dependencies", byName(getZypperDependents))

	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *ZypperPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *ZypperPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func zypperChanges(kind string, names []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(names))
	for _, name := range names {
		changes = append(changes, sdk.Change{
			Kind:   kind,
			Action: action,
			Name:   name,
		})
	}
	return changes
}

func (p *ZypperPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, settings ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sel, err := parseSelection(items, settings)
	if err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("zypper is not available on this system; this plugin requires openSUSE or SUSE Linux")
	}

	queryPriv := sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	var alreadyInstalled []sdk.Result
	var toInstall []ZypperItem
	for _, item := range items {
		allPresent := true
		for _, name := range item.effectivePackages() {
			present, err := p.isResolvableInstalled(ctx, queryPriv, sel.kind, name)
			if err != nil {
				return nil, err
			}
			if !present {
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

func (p *ZypperPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, settings ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sel, err := parseSelection(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: zypperChanges(sel.kind, item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	fmt.Printf("Installing %ss: %s\n", sel.kind, strings.Join(sel.names, ", "))
	if err := p.run(ctx, cc.Request, append([]string{"--non-interactive", "install", "--type", sel.kind}, sel.names...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: zypperChanges(sel.kind, item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *ZypperPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, settings ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sel, err := parseSelection(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: zypperChanges(sel.kind, item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}
	fmt.Printf("Removing %ss: %s\n", sel.kind, strings.Join(sel.names, ", "))
	if err := p.run(ctx, cc.Request, append([]string{"--non-interactive", "remove", "--type", sel.kind}, sel.names...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: zypperChanges(sel.kind, item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

// handleUpgrade upgrades every installed package, or only the named packages.
func (p *ZypperPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, _ ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		var pkgs []string
		seen := make(map[string]bool)
		for _, item := range items {
			names := item.effectivePackages()
			if len(names) == 0 {
				return nil, fmt.Errorf("invalid package name: %q", item.ID)
			}
			for _, pkg := range names {
				if rpm.IsFile(pkg) {
					return nil, errRPMFile
				}
				if strings.TrimSpace(pkg) == "" || strings.HasPrefix(pkg, "-") {
					return nil, fmt.Errorf("invalid package name: %q", pkg)
				}
				if !seen[pkg] {
					seen[pkg] = true
					pkgs = append(pkgs, pkg)
				}
			}
		}
		if cc.Options.DryRun {
			results := make([]sdk.Result, 0, len(items))
			for _, item := range items {
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusPlanned,
					Changes: zypperChanges(kindPackage, item.effectivePackages(), "upgrade"),
				})
			}
			return results, nil
		}
		if err := p.run(ctx, cc.Request, append([]string{"--non-interactive", "update"}, pkgs...)...); err != nil {
			return nil, err
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusUpgraded,
				Changes: zypperChanges(kindPackage, item.effectivePackages(), "upgraded"),
			})
		}
		return results, nil
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "zypper", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.run(ctx, cc.Request, "--non-interactive", "update"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "zypper", Status: sdk.StatusUpgraded}}, nil
}

func (p *ZypperPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, _ ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes every repository, use upgrade to update packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "zypper", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	fmt.Println("Updating package repositories...")
	if err := p.run(ctx, cc.Request, "--non-interactive", "refresh"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "zypper", Status: sdk.StatusUpgraded}}, nil
}

func (p *ZypperPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, settings ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	searchTerm, err := searchPhrase(items, settings)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Searching for: %s\n", searchTerm)
	if err := p.run(ctx, cc.Request, "search", "--search-descriptions", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *ZypperPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, _ ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, cc.Request, "search", "--installed-only"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "zypper", Status: sdk.StatusInstalled}}, nil
}

func (p *ZypperPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []ZypperItem, settings ZypperSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-zypper",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		sel, err := parseSelection(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, name := range sel.names {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: name,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install Zypper %s %s", sel.kind, name),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		sel, err := parseSelection(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, name := range sel.names {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: name,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove Zypper %s %s", sel.kind, name),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "zypper",
				Scope:  sdk.ScopeSystem,
				Detail: "Upgrade all Zypper packages",
			})
			return desc, nil
		}
		for _, item := range items {
			for _, name := range item.effectivePackages() {
				if rpm.IsFile(name) {
					return sdk.Description{}, errRPMFile
				}
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: name,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Upgrade Zypper package %s", name),
				})
			}
		}
		return desc, nil
	case "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it refreshes every repository, use upgrade to update packages")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "zypper",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh Zypper repositories",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes zypper with the privilege advertised for req.
func (p *ZypperPlugin) run(ctx context.Context, req sdk.Request, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	if !p.IsAvailable() {
		return fmt.Errorf("zypper is not available on this system; this plugin requires openSUSE or SUSE Linux")
	}
	err := sdk.ExecOperationWithContext(ctx, *privilege, "zypper", args...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return rebootNotice(err)
}

// exitRebootNeeded is ZYPPER_EXIT_INF_REBOOT_NEEDED: the transaction succeeded
// but a package asks for a reboot.
const exitRebootNeeded = 102

// rebootNotice turns zypper's informational reboot status into success with a
// notice on stderr. Every other status stays an error with its native code.
func rebootNotice(err error) error {
	var auth *sdk.AuthorizationError
	if err == nil || errors.As(err, &auth) || sdk.ExitStatus(err) != exitRebootNeeded {
		return err
	}
	fmt.Fprintln(os.Stderr, "Notice: zypper finished, and a reboot is required to complete the changes")
	return nil
}

func searchPhrase(items []ZypperItem, settings ZypperSettings) (string, error) {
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
	sdk.Serve(NewZypperPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
