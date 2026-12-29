package main

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// YayItem is the per-item payload accepted by the Yay plugin.
type YayItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i YayItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i YayItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// YaySettings holds provider-wide settings for Yay commands.
type YaySettings struct {
	Query string `json:"query,omitempty"`
}

// YayPlugin implements the Yay package manager over protocol v2.
type YayPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[YayItem, YaySettings]
}

// NewYayPlugin creates a new Yay plugin wired for protocol v2.
func NewYayPlugin() *YayPlugin {
	userPriv := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-yay",
		Version:     version,
		Description: "Yay AUR helper for Arch Linux",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"yay", "aur", "arch", "linux"},
		Provides:    []string{"yay"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Privilege:   userPriv,
				Description: "Ensure packages are installed using Yay",
				Usage:       "Install any requested packages not already present",
			},
			{
				Name:        sdk.CommandInstall,
				Privilege:   userPriv,
				Description: "Install packages using Yay",
				Usage:       "Install one or more packages with dependency resolution",
			},
			{
				Name:        sdk.CommandUninstall,
				Privilege:   userPriv,
				Description: "Uninstall packages using Yay",
				Usage:       "Remove one or more packages from the system",
			},
			{
				Name:        sdk.CommandUpgrade,
				Privilege:   userPriv,
				Description: "Synchronize repositories and upgrade all packages",
				Usage:       "Perform a full system and AUR upgrade",
			},
			{
				Name:        "update",
				Privilege:   userPriv,
				Description: "Synchronize repositories and upgrade all packages",
				Usage:       "Perform a full system and AUR upgrade",
			},
			{
				Name:        "search",
				Privilege:   userPriv,
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
			},
			{
				Name:        sdk.CommandList,
				Privilege:   userPriv,
				Description: "List packages",
				Usage:       "List installed packages",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Privilege:   userPriv,
				Description: "Check whether packages are installed",
				Usage:       "Report per-item installed or not_installed status",
			},
		},
	}

	plugin := &YayPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "yay"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *YayPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[YayItem, YaySettings](info)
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
func (p *YayPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *YayPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectYayOperands(items []YayItem, missing string) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("%s", missing)
	}
	var operands []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("invalid operand %q: provide package names or search terms, not yay options", item.ID)
		}
		for _, arg := range pkgs {
			if strings.TrimSpace(arg) == "" || strings.HasPrefix(arg, "-") {
				return nil, fmt.Errorf("invalid operand %q: provide package names or search terms, not yay options", arg)
			}
			operands = append(operands, arg)
		}
	}
	if len(operands) == 0 {
		return nil, fmt.Errorf("%s", missing)
	}
	return operands, nil
}

func yayChanges(packages []string, action string) []sdk.Change {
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

func (p *YayPlugin) listInstalledSet(ctx context.Context, requested []string) (map[string]bool, error) {
	output, err := p.runYayOutput(ctx, "-Qq")
	if err != nil {
		return nil, err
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
func (p *YayPlugin) satisfied(ctx context.Context, pkg string) (bool, error) {
	_, err := p.runYayOutput(ctx, "-T", withoutRepository(pkg))
	if err != nil && sdk.ExitStatus(err) != exitUnsatisfied {
		return false, fmt.Errorf("yay version check for %s: %w", pkg, err)
	}
	return err == nil, nil
}

// removalTargets returns the names to remove. pacman -R takes no repository or
// version relation, so an unmet request stops the removal here.
func (p *YayPlugin) removalTargets(ctx context.Context, packages []string) ([]string, error) {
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

func (p *YayPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []YayItem, settings YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectYayOperands(items, "no packages specified")
	if err != nil {
		return nil, err
	}
	installed, err := p.listInstalledSet(ctx, packages)
	if err != nil {
		return nil, err
	}
	var alreadyInstalled []sdk.Result
	var toInstall []YayItem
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

func (p *YayPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []YayItem, _ YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectYayOperands(items, "no packages specified")
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: yayChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	args := yayMutationArgs(ctx, "-S", "--needed", "--noconfirm", "--answerdiff=None", "--answerclean=None")
	if err := p.runYay(ctx, true, append(args, packages...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: yayChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *YayPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []YayItem, _ YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectYayOperands(items, "no packages specified")
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: yayChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}
	targets, err := p.removalTargets(ctx, packages)
	if err != nil {
		return nil, err
	}
	args := yayMutationArgs(ctx, "-R", "--noconfirm")
	if err := p.runYay(ctx, false, append(args, targets...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: yayChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *YayPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []YayItem, _ YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("upgrade takes no arguments; it synchronizes and upgrades all packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "yay", Status: sdk.StatusPlanned}}, nil
	}
	flag := "-Syu"
	if cc.Options.Offline {
		flag = "-Su"
	}
	// Arch does not support partial upgrades: never refresh with -Sy alone.
	if err := p.runYay(ctx, true, yayMutationArgs(ctx, flag, "--noconfirm")...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "yay", Status: sdk.StatusUpgraded}}, nil
}

func (p *YayPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []YayItem, _ YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it synchronizes and upgrades all packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "yay", Status: sdk.StatusPlanned}}, nil
	}
	flag := "-Syu"
	if cc.Options.Offline {
		flag = "-Su"
	}
	// Arch does not support partial upgrades: never refresh with -Sy alone.
	if err := p.runYay(ctx, true, yayMutationArgs(ctx, flag, "--noconfirm")...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "yay", Status: sdk.StatusUpgraded}}, nil
}

func (p *YayPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []YayItem, settings YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var operands []string
	if strings.TrimSpace(settings.Query) != "" {
		if strings.HasPrefix(settings.Query, "-") {
			return nil, fmt.Errorf("invalid operand %q: provide package names or search terms, not yay options", settings.Query)
		}
		operands = append(operands, settings.Query)
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			if strings.HasPrefix(item.Query, "-") {
				return nil, fmt.Errorf("invalid operand %q: provide package names or search terms, not yay options", item.Query)
			}
			operands = append(operands, item.Query)
			continue
		}
		pkgs := item.effectivePackages()
		for _, arg := range pkgs {
			if strings.TrimSpace(arg) == "" || strings.HasPrefix(arg, "-") {
				return nil, fmt.Errorf("invalid operand %q: provide package names or search terms, not yay options", arg)
			}
			operands = append(operands, arg)
		}
	}
	if len(operands) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}
	if err := p.runYay(ctx, false, append([]string{"-Ss"}, operands...)...); err != nil {
		return nil, err
	}
	return cc.ItemResults(strings.Join(operands, " "), sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *YayPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []YayItem, _ YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed to query packages")
	}
	if err := p.runYay(ctx, false, "-Q"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "yay", Status: sdk.StatusInstalled}}, nil
}

func (p *YayPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []YayItem, _ YaySettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectYayOperands(items, "no packages specified")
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

func (p *YayPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []YayItem, _ YaySettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-yay",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectYayOperands(items, "no packages specified")
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install AUR/Arch package %s with yay", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectYayOperands(items, "no packages specified")
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove package %s with yay", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade, "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("%s takes no arguments; it synchronizes and upgrades all packages", targetCommand)
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "yay",
			Scope:  sdk.ScopeSystem,
			Detail: "Synchronize repositories and upgrade all packages with yay -Syu",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// yayMutationArgs keeps yay's own sudo from asking for a password in unattended
// runs. A configured sudoloop ignores sudoflags: it runs a plain `sudo -v` and
// repeats it until it succeeds.
func yayMutationArgs(ctx context.Context, args ...string) []string {
	if sdk.IsUnattended(ctx) {
		args = append(args, "--sudoflags=-n", "--sudoloop=false")
	}
	return args
}

func (p *YayPlugin) resolveUserPrivilege() (sdk.OperationPrivilege, error) {
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return sdk.OperationPrivilege{}, fmt.Errorf("resolve yay build user: %w", err)
	}
	if identity.UID == "0" {
		return sdk.OperationPrivilege{}, sdk.NewAuthorizationRequiredError("yay must never run as root; run DevEx as a regular user or preserve the invoking account with SUDO_USER", nil)
	}
	return sdk.OperationPrivilege{Scope: sdk.ScopeUser, User: identity}, nil
}

func (p *YayPlugin) runYayOutput(ctx context.Context, args ...string) (string, error) {
	privilege, err := p.resolveUserPrivilege()
	if err != nil {
		return "", err
	}
	if _, err := exec.LookPath("yay"); err != nil {
		return "", fmt.Errorf("yay is unavailable: install yay from a trusted Arch source as a regular user, then retry: %w", err)
	}
	var stdout bytes.Buffer
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: privilege,
		Name:      "yay",
		Args:      args,
	}, sdk.OperationIO{Stdout: &stdout, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("yay %s failed; check the output above and sudo access for yay's pacman step: %w", args[0], err)
	}
	return stdout.String(), nil
}

func (p *YayPlugin) runYay(ctx context.Context, builds bool, args ...string) error {
	privilege, err := p.resolveUserPrivilege()
	if err != nil {
		return err
	}
	if _, err := exec.LookPath("yay"); err != nil {
		return fmt.Errorf("yay is unavailable: install yay from a trusted Arch source as a regular user, then retry: %w", err)
	}
	if builds {
		if _, err := exec.LookPath("git"); err != nil {
			return fmt.Errorf("git is required for AUR builds; install prerequisites with sudo pacman -S --needed git base-devel: %w", err)
		}
		if err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: privilege, Name: "pacman", Args: []string{"-Q", "base-devel"}}, sdk.OperationIO{}); err != nil {
			return fmt.Errorf("cannot verify base-devel for AUR builds; install prerequisites with sudo pacman -S --needed git base-devel: %w", err)
		}
	}
	// yay alone authorizes its native pacman step through sudo. Never elevate yay.
	if err := sdk.ExecOperationWithContext(ctx, privilege, "yay", args...); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("yay %s failed; check the output above and sudo access for yay's pacman step (run `sudo -v`, then retry): %w", args[0], err)
	}
	return nil
}

func main() {
	sdk.Serve(NewYayPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
