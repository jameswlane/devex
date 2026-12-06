package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// brewPrefixes are Homebrew's supported install locations: Apple Silicon,
// Intel macOS, then Linux. They are checked when brew is not on PATH, which is
// common for noninteractive shells that never ran `brew shellenv`.
var brewPrefixes = []string{
	"/opt/homebrew/bin/brew",
	"/usr/local/bin/brew",
	"/home/linuxbrew/.linuxbrew/bin/brew",
}

// brewPackageName accepts formula and Cask tokens, optionally tap-qualified
// (user/tap/name) or versioned (python@3.12). It never accepts an option.
var brewPackageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.@-]*(/[A-Za-z0-9][A-Za-z0-9+_.@-]*){0,2}$`)

var userScope = &sdk.OperationPrivilege{Scope: sdk.ScopeUser}

// BrewItem is the per-item payload accepted by the Homebrew plugin.
type BrewItem struct {
	sdk.PackagesItem
	Cask    bool   `json:"cask,omitempty"`
	Formula bool   `json:"formula,omitempty"`
	Query   string `json:"query,omitempty"`
}

func (i BrewItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i BrewItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// BrewSettings holds provider-wide settings for Homebrew commands.
type BrewSettings struct {
	Cask    bool   `json:"cask,omitempty"`
	Formula bool   `json:"formula,omitempty"`
	Query   string `json:"query,omitempty"`
}

// BrewPlugin implements the Homebrew package manager over plugin protocol v2.
type BrewPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[BrewItem, BrewSettings]
	brew     string
}

// NewBrewPlugin creates a new Homebrew plugin wired for protocol v2.
func NewBrewPlugin() *BrewPlugin {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-brew",
		Version:     version,
		Description: "Homebrew package manager for macOS and Linux",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"brew", "homebrew", "macos", "linux"},
		Provides:    []string{"brew"},
		Roles:       []string{"package-manager"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Privilege:   userScope,
				Description: "Ensure packages are installed using Homebrew",
				Usage:       "Install any requested packages not already present via Homebrew",
			},
			{
				Name:        sdk.CommandInstall,
				Privilege:   userScope,
				Description: "Install packages using Homebrew",
				Usage:       "Install one or more formulae or Casks using Homebrew",
				Flags: map[string]string{
					"cask":    "Install as Homebrew Cask",
					"formula": "Install as Homebrew formula",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Privilege:   userScope,
				Description: "Uninstall packages using Homebrew",
				Usage:       "Remove one or more formulae or Casks using Homebrew",
				Flags: map[string]string{
					"cask":    "Uninstall as Homebrew Cask",
					"formula": "Uninstall as Homebrew formula",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Privilege:   userScope,
				Description: "Check whether requested packages are installed",
				Usage:       "Report per-item installed or not_installed status (no selector checks formulae, then Casks)",
			},
			{
				Name:        "update",
				Privilege:   userScope,
				Description: "Update package repositories",
				Usage:       "Fetch the newest Homebrew and formula/Cask definitions",
			},
			{
				Name:        sdk.CommandUpgrade,
				Privilege:   userScope,
				Description: "Upgrade installed packages",
				Usage:       "Upgrade all outdated packages when no items are supplied, or only the named items",
			},
			{
				Name:        "search",
				Privilege:   userScope,
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
			},
			{
				Name:        sdk.CommandList,
				Privilege:   userScope,
				Description: "List packages",
				Usage:       "List installed packages",
			},
		},
	}

	plugin := &BrewPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "brew"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *BrewPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[BrewItem, BrewSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle("update", p.handleUpdate)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *BrewPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *BrewPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

// findBrew returns the Homebrew executable from PATH or a standard prefix.
func findBrew() (string, error) {
	if path, err := exec.LookPath("brew"); err == nil {
		return path, nil
	}
	for _, candidate := range brewPrefixes {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("homebrew is not installed: brew was not found on PATH or in %s; install it from https://brew.sh, then add it to your shell with `eval \"$(<prefix>/bin/brew shellenv)\"`", strings.Join(brewPrefixes, ", "))
}

func (p *BrewPlugin) ensureBrew() error {
	brew, err := findBrew()
	if err != nil {
		return err
	}
	p.brew = brew
	return nil
}

type resolvedBrewItem struct {
	id       string
	selector string
	packages []string
}

type selectorGroup struct {
	selector string
	packages []string
}

func resolveSelector(item BrewItem, settings BrewSettings) (string, error) {
	cask := settings.Cask || item.Cask
	formula := settings.Formula || item.Formula
	for key, val := range item.Options {
		switch key {
		case "cask":
			b, ok := val.(bool)
			if !ok {
				return "", fmt.Errorf("unsupported Homebrew option %q: expected boolean value", key)
			}
			if b {
				cask = true
			}
		case "formula":
			b, ok := val.(bool)
			if !ok {
				return "", fmt.Errorf("unsupported Homebrew option %q: expected boolean value", key)
			}
			if b {
				formula = true
			}
		default:
			return "", fmt.Errorf("unsupported Homebrew option %q: only --cask and --formula are accepted", key)
		}
	}
	if cask && formula {
		return "", fmt.Errorf("use either --cask or --formula, not both")
	}
	if cask {
		return "--cask", nil
	}
	if formula {
		return "--formula", nil
	}
	return "", nil
}

func validateBrewPackageName(pkg string) error {
	if strings.HasPrefix(pkg, "-") {
		return fmt.Errorf("unsupported Homebrew option %q: only --cask and --formula are accepted", pkg)
	}
	if !brewPackageName.MatchString(pkg) || strings.Contains(pkg, "..") {
		return fmt.Errorf("invalid Homebrew package name %q", pkg)
	}
	return nil
}

func resolveBrewItems(items []BrewItem, settings BrewSettings) ([]resolvedBrewItem, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	resolved := make([]resolvedBrewItem, 0, len(items))
	for _, item := range items {
		selector, err := resolveSelector(item, settings)
		if err != nil {
			return nil, err
		}
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := validateBrewPackageName(pkg); err != nil {
				return nil, err
			}
		}
		resolved = append(resolved, resolvedBrewItem{
			id:       item.itemID(),
			selector: selector,
			packages: pkgs,
		})
	}
	return resolved, nil
}

func groupBySelector(items []resolvedBrewItem) []selectorGroup {
	index := make(map[string]int)
	seen := make(map[string]map[string]bool)
	var groups []selectorGroup
	for _, item := range items {
		idx, ok := index[item.selector]
		if !ok {
			idx = len(groups)
			index[item.selector] = idx
			seen[item.selector] = make(map[string]bool)
			groups = append(groups, selectorGroup{selector: item.selector})
		}
		for _, pkg := range item.packages {
			if !seen[item.selector][pkg] {
				seen[item.selector][pkg] = true
				groups[idx].packages = append(groups[idx].packages, pkg)
			}
		}
	}
	return groups
}

// selectionArgs builds verb [selector] packages...
func selectionArgs(verb, selector string, packages []string) []string {
	args := []string{verb}
	if selector != "" {
		args = append(args, selector)
	}
	return append(args, packages...)
}

func (p *BrewPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.packages, "install"),
			})
		}
		return results, nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	for _, group := range groupBySelector(resolved) {
		cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(group.packages, ", ")), 50)
		fmt.Printf("Installing packages: %s\n", strings.Join(group.packages, ", "))
		if err := p.runBrew(ctx, selectionArgs("install", group.selector, group.packages)...); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusInstalled,
			Changes: packageChanges(item.packages, "installed"),
		})
	}
	return results, nil
}

func (p *BrewPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, len(resolved))
	var missingItems []BrewItem
	var missingIdx []int

	for i, item := range resolved {
		installed, err := p.arePackagesInstalled(ctx, item.selector, item.packages)
		if err != nil {
			return nil, err
		}
		if installed {
			results[i] = sdk.Result{
				Item:   item.id,
				Status: sdk.StatusAlreadyInstalled,
			}
		} else {
			missingItems = append(missingItems, items[i])
			missingIdx = append(missingIdx, i)
		}
	}

	if len(missingItems) == 0 {
		return results, nil
	}

	installedResults, err := p.handleInstall(ctx, cc, missingItems, settings)
	if err != nil {
		return nil, err
	}
	for j, idx := range missingIdx {
		if j < len(installedResults) {
			results[idx] = installedResults[j]
		}
	}
	return results, nil
}

func (p *BrewPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.packages, "remove"),
			})
		}
		return results, nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	for _, group := range groupBySelector(resolved) {
		cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(group.packages, ", ")), 50)
		fmt.Printf("Removing packages: %s\n", strings.Join(group.packages, ", "))
		if err := p.runBrew(ctx, selectionArgs("uninstall", group.selector, group.packages)...); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusRemoved,
			Changes: packageChanges(item.packages, "removed"),
		})
	}
	return results, nil
}

func (p *BrewPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, _ BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("update takes no arguments; use upgrade to upgrade packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "brew", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	fmt.Println("Updating package repositories...")
	if err := p.runBrew(ctx, "update"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "brew", Status: sdk.StatusUpgraded}}, nil
}

func (p *BrewPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		selector, err := resolveSelector(BrewItem{}, settings)
		if err != nil {
			return nil, err
		}
		if cc.Options.DryRun {
			return []sdk.Result{{Item: "brew", Status: sdk.StatusPlanned}}, nil
		}
		if err := p.ensureBrew(); err != nil {
			return nil, err
		}
		if err := p.runBrew(ctx, selectionArgs("upgrade", selector, nil)...); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "brew", Status: sdk.StatusUpgraded}}, nil
	}

	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.packages, "upgrade"),
			})
		}
		return results, nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	for _, group := range groupBySelector(resolved) {
		if err := p.runBrew(ctx, selectionArgs("upgrade", group.selector, group.packages)...); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusUpgraded,
			Changes: packageChanges(item.packages, "upgraded"),
		})
	}
	return results, nil
}

// handleIsInstalled checks each package with `brew list --versions`, which
// exits 1 without diagnostics when a package is absent. Without a selector a
// package counts as installed when it is either a formula or a Cask, matching
// how `brew install NAME` resolves names.
func (p *BrewPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		installed, err := p.arePackagesInstalled(ctx, item.selector, item.packages)
		if err != nil {
			return results, err
		}
		status := sdk.StatusInstalled
		if !installed {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.id,
			Status: status,
		})
	}
	return results, nil
}

func (p *BrewPlugin) arePackagesInstalled(ctx context.Context, selector string, packages []string) (bool, error) {
	selectors := []string{selector}
	if selector == "" {
		selectors = []string{"--formula", "--cask"}
	}
	for _, pkg := range packages {
		installed := false
		for _, kind := range selectors {
			found, err := p.listed(ctx, kind, pkg)
			if err != nil {
				return false, err
			}
			if found {
				installed = true
				break
			}
		}
		if !installed {
			return false, nil
		}
	}
	return true, nil
}

func (p *BrewPlugin) listed(ctx context.Context, selector, pkg string) (bool, error) {
	var stdout, stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: *userScope, Name: p.brew, Args: []string{"list", "--versions", selector, pkg}}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if err == nil {
		_, _ = os.Stdout.Write(stdout.Bytes())
		return true, nil
	}
	var exitErr *exec.ExitError
	// Homebrew uses status 1 both for absence and for failures; only a silent
	// status 1 means the query ran and found nothing.
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.TrimSpace(stderr.String()) == "" {
		return false, nil
	}
	_, _ = os.Stderr.Write(stderr.Bytes())
	return false, fmt.Errorf("homebrew query failed for %q: %w", pkg, err)
}

func (p *BrewPlugin) handleSearch(ctx context.Context, _ *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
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
	if strings.HasPrefix(searchTerm, "-") {
		return nil, fmt.Errorf("search term %q must not start with '-'", searchTerm)
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	fmt.Printf("Searching for: %s\n", searchTerm)

	if err := sdk.ExecOperationWithContext(ctx, *userScope, p.brew, "search", searchTerm); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: searchTerm, Status: sdk.StatusInstalled}}, nil
}

func (p *BrewPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, _ []BrewItem, _ BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	if err := sdk.ExecOperationWithContext(ctx, *userScope, p.brew, "list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "brew", Status: sdk.StatusInstalled}}, nil
}

func (p *BrewPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []BrewItem, settings BrewSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-brew",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		resolved, err := resolveBrewItems(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, pkg := range item.packages {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Install Homebrew package %s", pkg),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		resolved, err := resolveBrewItems(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, pkg := range item.packages {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Uninstall Homebrew package %s", pkg),
				})
			}
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "brew",
				Scope:  sdk.ScopeUser,
				Detail: "Upgrade outdated Homebrew packages",
			})
			return desc, nil
		}
		resolved, err := resolveBrewItems(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, pkg := range item.packages {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Upgrade Homebrew package %s", pkg),
				})
			}
		}
		return desc, nil
	case "update":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "brew",
			Scope:  sdk.ScopeUser,
			Detail: "Update Homebrew formulae and Casks",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func packageChanges(packages []string, action string) []sdk.Change {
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

func main() {
	sdk.Serve(NewBrewPlugin())
}

// runBrew disables Homebrew's prompts for DevEx's mutating operations.
func (p *BrewPlugin) runBrew(ctx context.Context, args ...string) error {
	return sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: *userScope, Name: p.brew, Args: args, Env: []string{"NONINTERACTIVE=1"}}, sdk.OperationIO{Stdout: os.Stdout, Stderr: os.Stderr})
}
