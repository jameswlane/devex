package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// PacmanItem is the per-item payload accepted by the Pacman plugin.
type PacmanItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i PacmanItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i PacmanItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// PacmanSettings holds provider-wide settings for Pacman commands.
type PacmanSettings struct {
	Query string `json:"query,omitempty"`
}

// PacmanPlugin implements the Pacman package manager over protocol v2.
type PacmanPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[PacmanItem, PacmanSettings]
}

// NewPacmanPlugin creates a new Pacman plugin wired for protocol v2.
func NewPacmanPlugin() *PacmanPlugin {
	sysPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-pacman",
		Version:     version,
		Description: "Pacman package manager for Arch Linux",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"pacman", "arch", "linux"},
		Provides:    []string{"pacman"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure packages are installed using Pacman",
				Usage:       "Install any requested packages not already present (pacman -S --needed --noconfirm)",
				Privilege:   sysPriv,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using Pacman",
				Usage:       "Install one or more packages with dependency resolution",
				Privilege:   sysPriv,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using Pacman",
				Usage:       "Remove one or more packages from the system",
				Privilege:   sysPriv,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Refresh repositories and upgrade the entire system",
				Usage:       "Perform a full rolling-release upgrade using pacman -Syu --noconfirm",
				Privilege:   sysPriv,
			},
			{
				Name:        "update",
				Description: "Refresh repositories and upgrade the entire system",
				Usage:       "Perform a full rolling-release upgrade using pacman -Syu --noconfirm",
				Privilege:   sysPriv,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages",
				Privilege:   userPriv,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether all requested packages are installed",
				Usage:       "Report per-item installed or not_installed status; local database failures return an error",
				Privilege:   userPriv,
			},
		},
	}

	plugin := &PacmanPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "pacman"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *PacmanPlugin) initProvider(info sdk.PluginInfo) {
	info.Commands = append(info.Commands, sdk.PluginCommand{Name: sdk.CommandAutoremove, Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Description: "Remove orphaned packages"})
	prov := sdk.NewProvider[PacmanItem, PacmanSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandAutoremove, handleAutoremove)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", byName(repositoryStatus))
	prov.HandlePackageQuery(sdk.CommandSecurityUpdates, "Check for security updates", byName(securityUpdates))
	prov.HandlePackageQuery(sdk.CommandPackageInfo, "Read installed package information", byName(packageInfo))
	prov.HandlePackageQuery(sdk.CommandDependents, "List installed reverse dependencies", byName(getPacmanDependents))

	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *PacmanPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *PacmanPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectPacmanPackages(items []PacmanItem) ([]string, error) {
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

func pacmanChanges(packages []string, action string) []sdk.Change {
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

func (p *PacmanPlugin) listInstalledSet(ctx context.Context, requested []string) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output, err := sdk.ExecCommandOutputWithContext(ctx, "pacman", "-Qq")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) != 0 {
			return nil, fmt.Errorf("pacman is-installed: %w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, fmt.Errorf("pacman is-installed: %w", err)
	}
	installed := make(map[string]bool)
	for _, name := range strings.Fields(output) {
		installed[name] = true
	}
	// pacman checks a request with a version or repository, such as git>=2.40
	// or extra/git.
	for _, pkg := range requested {
		if name := bareName(pkg); name == pkg || !installed[name] {
			continue
		}
		satisfied, err := p.satisfied(ctx, pkg)
		if err != nil {
			return nil, err
		}
		installed[pkg] = satisfied
	}
	return installed, nil
}

// exitUnsatisfied is the status of pacman -T when a dependency is not met.
const exitUnsatisfied = 127

// satisfied reports whether an installed package meets the request.
func (p *PacmanPlugin) satisfied(ctx context.Context, pkg string) (bool, error) {
	_, err := sdk.ExecCommandOutputWithContext(ctx, "pacman", "-T", withoutRepository(pkg))
	if err != nil && sdk.ExitStatus(err) != exitUnsatisfied {
		return false, fmt.Errorf("pacman version check for %s: %w", pkg, err)
	}
	return err == nil, nil
}

// removalTargets returns the names to remove. pacman -R takes no repository or
// version relation, so an unmet request stops the removal here.
func (p *PacmanPlugin) removalTargets(ctx context.Context, packages []string) ([]string, error) {
	targets := make([]string, 0, len(packages))
	for _, pkg := range packages {
		name := bareName(pkg)
		if name != pkg {
			satisfied, err := p.satisfied(ctx, pkg)
			if err != nil {
				return nil, err
			}
			if !satisfied {
				return nil, fmt.Errorf("cannot remove %s: no installed package matches", pkg)
			}
		}
		targets = append(targets, name)
	}
	return targets, nil
}

// withoutRepository drops the repository from a request such as extra/git,
// which only tells pacman -S where to install from.
func withoutRepository(pkg string) string {
	return pkg[strings.LastIndex(pkg, "/")+1:]
}

// bareName drops the repository and version relation from a package request.
func bareName(pkg string) string {
	pkg = withoutRepository(pkg)
	if end := strings.IndexAny(pkg, "<=>"); end >= 0 {
		return pkg[:end]
	}
	return pkg
}

func (p *PacmanPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, settings PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectPacmanPackages(items)
	if err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx, packages)
	if err != nil {
		return nil, err
	}
	var alreadyInstalled []sdk.Result
	var toInstall []PacmanItem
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

func (p *PacmanPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectPacmanPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: pacmanChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	cmdArgs := append([]string{"-S", "--needed", "--noconfirm"}, packages...)
	if err := p.run(ctx, cc.Request, cmdArgs...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: pacmanChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *PacmanPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectPacmanPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: pacmanChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 10)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	targets, err := p.removalTargets(ctx, packages)
	if err != nil {
		return nil, err
	}
	cmdArgs := append([]string{"-R", "--noconfirm"}, targets...)
	if err := p.run(ctx, cc.Request, cmdArgs...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: pacmanChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *PacmanPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("upgrade takes no arguments; Arch Linux does not support partial upgrades")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "pacman", Status: sdk.StatusPlanned}}, nil
	}
	flag, message := "-Syu", "Refreshing repositories and upgrading the entire system..."
	if cc.Options.Offline {
		flag, message = "-Su", "Upgrading the entire system without refreshing repositories..."
	}
	fmt.Println(message)
	if err := p.run(ctx, cc.Request, flag, "--noconfirm"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "pacman", Status: sdk.StatusUpgraded}}, nil
}

func (p *PacmanPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it upgrades the entire system")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "pacman", Status: sdk.StatusPlanned}}, nil
	}
	flag, message := "-Syu", "Refreshing repositories and upgrading the entire system..."
	if cc.Options.Offline {
		flag, message = "-Su", "Upgrading the entire system without refreshing repositories..."
	}
	fmt.Println(message)
	if err := p.run(ctx, cc.Request, flag, "--noconfirm"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "pacman", Status: sdk.StatusUpgraded}}, nil
}

func (p *PacmanPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, settings PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
	if len(parts) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}

	searchTerm := strings.Join(parts, " ")
	fmt.Printf("Searching for: %s\n", searchTerm)

	if strings.HasPrefix(searchTerm, "-") {
		return nil, fmt.Errorf("search term must not start with '-'")
	}
	if err := p.run(ctx, cc.Request, "-Ss", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *PacmanPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed to query packages")
	}
	if err := p.run(ctx, cc.Request, "-Q"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "pacman", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled lists the local package names via `pacman -Qq` and reports
// per-item installed/not_installed results with exit 0. Any failure of that
// listing is a failed query, not absence.
func (p *PacmanPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectPacmanPackages(items)
	if err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx, packages)
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			if !installed[pkg] {
				allPresent = false
				break
			}
		}
		status := sdk.StatusInstalled
		if !allPresent {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}

func (p *PacmanPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []PacmanItem, _ PacmanSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-pacman",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectPacmanPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install Pacman package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectPacmanPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove Pacman package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade, "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("%s takes no arguments", targetCommand)
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "pacman",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh repositories and upgrade all Pacman packages (-Syu)",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (p *PacmanPlugin) run(ctx context.Context, req sdk.Request, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	var stderr stderrTail
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *privilege,
		Name:      "pacman",
		Args:      args,
	}, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: io.MultiWriter(os.Stderr, &stderr)})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && len(stderr) != 0 {
		return fmt.Errorf("pacman %s: %w: %s", req.Command, err, strings.TrimSpace(string(stderr)))
	}
	return err
}

// Keep only the last 4 KiB even when a native command emits extensive output.
type stderrTail []byte

func (t *stderrTail) Write(data []byte) (int, error) {
	const limit = 4096
	n := len(data)
	if n >= limit {
		*t = append((*t)[:0], data[n-limit:]...)
	} else {
		*t = append(*t, data...)
		if len(*t) > limit {
			*t = (*t)[len(*t)-limit:]
		}
	}
	return n, nil
}

func main() {
	sdk.Serve(NewPacmanPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
