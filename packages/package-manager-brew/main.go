package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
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
var brewPackageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.@-]*(/[A-Za-z0-9][A-Za-z0-9+_.@-]*/[A-Za-z0-9][A-Za-z0-9+_.@-]*)?$`)

var userScope = &sdk.OperationPrivilege{Scope: sdk.ScopeUser}

// BrewItem is the per-item payload accepted by the Homebrew plugin.
type BrewItem struct {
	sdk.PackagesItem `devex:"operands=install:tap|ensure-installed:tap|upgrade:tap"`

	Cask    bool     `json:"cask,omitempty" devex:"description=Install or query packages as Homebrew Casks"`
	Formula bool     `json:"formula,omitempty" devex:"description=Install or query packages as Homebrew formulae"`
	Tap     *BrewTap `json:"tap,omitempty" devex:"description=Homebrew tap required before installing this item"`
	Query   string   `json:"query,omitempty" devex:"description=Search query string"`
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

// BrewSettings holds provider-wide settings and command flags for Homebrew.
type BrewSettings struct {
	sdk.SettingsBase
	Taps         []BrewTap `json:"taps,omitempty" devex:"description=Homebrew taps added before the first install"`
	Analytics    *bool     `json:"analytics,omitempty" devex:"description=Set to false to run Homebrew with HOMEBREW_NO_ANALYTICS=1"`
	NoAutoUpdate bool      `json:"no_auto_update,omitempty" devex:"description=Run Homebrew with HOMEBREW_NO_AUTO_UPDATE=1"`
	CaskOptions  []string  `json:"cask_options,omitempty" devex:"description=Allowlisted Homebrew cask options passed via HOMEBREW_CASK_OPTS"`
	Cask         bool      `json:"cask,omitempty" devex:"description=Treat command operands as Homebrew Casks"`
	Formula      bool      `json:"formula,omitempty" devex:"description=Treat command operands as Homebrew formulae"`
	Query        string    `json:"query,omitempty" devex:"description=Search query string"`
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
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         "package-manager-brew",
		Version:      version,
		Description:  "Homebrew package manager for macOS and Linux",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"brew", "homebrew", "macos", "linux"},
		Provides:     []string{"brew"},
		Roles:        []string{"system-packages", "desktop-apps"},
		Requires:     []string{},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandItemFromOperand, Description: "Convert a package operand into a catalog item", Usage: "item-from-operand <package>"},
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
				Name:        sdk.CommandRepositoryStatus,
				Privilege:   userScope,
				Description: "Check package origin and repository status",
				Flags: map[string]string{
					"cask":    "Check the Homebrew Cask",
					"formula": "Check the Homebrew formula",
				},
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
	prov.HandleItemFromOperand(func(operand string) (any, error) {
		if !brewPackageName.MatchString(operand) {
			return nil, fmt.Errorf("invalid Homebrew package name %q", operand)
		}
		item := map[string]any{"packages": []string{operand}}
		if tap, ok := extractPackageTap(operand); ok {
			source := BrewTap{Name: tap}
			if err := validateBrewTap(source); err != nil {
				return nil, err
			}
			item["tap"] = source
		}
		return item, nil
	})
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageItemQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", p.handleRepositoryStatus)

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

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (p *BrewPlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.Schema()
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
	return "", fmt.Errorf("homebrew is not installed: brew was not found on PATH or in %s. Install it with 'devex install homebrew', or as https://brew.sh describes, then add it to your shell with `eval \"$(%s shellenv)\"`", strings.Join(brewPrefixes, ", "), installedBrew(runtime.GOOS, runtime.GOARCH))
}

// installedBrew is where Homebrew's installer puts brew on this system.
func installedBrew(goos, goarch string) string {
	switch {
	case goos != "darwin":
		return "/home/linuxbrew/.linuxbrew/bin/brew"
	case goarch == "arm64":
		return "/opt/homebrew/bin/brew"
	}
	return "/usr/local/bin/brew"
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
	tap      *BrewTap
}

type selectorGroup struct {
	selector string
	packages []string
}

func resolveSelector(item BrewItem, settings BrewSettings) (string, error) {
	for key := range item.Options {
		return "", fmt.Errorf("unsupported Homebrew option %q: use top-level cask, formula, or tap fields instead", key)
	}
	cask := settings.Cask || item.Cask
	formula := settings.Formula || item.Formula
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
		return fmt.Errorf("unsupported Homebrew option %q: use top-level cask or formula fields instead", pkg)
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
		if item.Tap != nil {
			if err := validateBrewTap(*item.Tap); err != nil {
				return nil, err
			}
		}
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := validateBrewPackageName(pkg); err != nil {
				return nil, err
			}
			if tapPrefix, qualified := extractPackageTap(pkg); qualified {
				if item.Tap == nil {
					return nil, fmt.Errorf("package %q requires tap %q; declare tap: {name: %q} on the brew item", pkg, tapPrefix, tapPrefix)
				}
				if normalizeTapName(item.Tap.Name) != normalizeTapName(tapPrefix) {
					return nil, fmt.Errorf("package %q references tap %q, which does not match declared tap %q", pkg, tapPrefix, item.Tap.Name)
				}
			}
		}
		var tapCopy *BrewTap
		if item.Tap != nil {
			t := *item.Tap
			tapCopy = &t
		}
		resolved = append(resolved, resolvedBrewItem{
			id:       item.itemID(),
			selector: selector,
			packages: pkgs,
			tap:      tapCopy,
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

func plannedInstallResults(resolved []resolvedBrewItem, uniqueTaps []BrewTap) []sdk.Result {
	tapByKey := make(map[string]BrewTap, len(uniqueTaps))
	for _, tap := range uniqueTaps {
		tapByKey[normalizeTapName(tap.Name)] = tap
	}
	itemTapKeys := make(map[string]bool)
	for _, item := range resolved {
		if item.tap != nil {
			itemTapKeys[normalizeTapName(item.tap.Name)] = true
		}
	}

	emitted := make(map[string]bool)
	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		var changes []sdk.Change
		if i == 0 {
			for _, tap := range uniqueTaps {
				key := normalizeTapName(tap.Name)
				if !itemTapKeys[key] && !emitted[key] {
					emitted[key] = true
					changes = append(changes, tapChange(tap, "tap", ""))
				}
			}
		}
		if item.tap != nil {
			key := normalizeTapName(item.tap.Name)
			if !emitted[key] {
				emitted[key] = true
				changes = append(changes, tapChange(tapByKey[key], "tap", ""))
			}
		}
		changes = append(changes, packageChanges(item.packages, "install")...)
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusPlanned,
			Changes: changes,
		})
	}
	return results
}

func (p *BrewPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBrewSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	uniqueTaps, err := collectUniqueTaps(settings.Taps, resolved)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return plannedInstallResults(resolved, uniqueTaps), nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	// Keep the tap ownership lock until the installs finish, so a concurrent
	// uninstall cannot untap a DevEx-owned tap these packages still need.
	addedTaps, unlockTaps, err := p.lockTapsForInstall(ctx, cc, settings, resolved)
	if err != nil {
		return nil, err
	}
	defer unlockTaps()

	for _, group := range groupBySelector(resolved) {
		cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(group.packages, ", ")), 50)
		fmt.Printf("Installing packages: %s\n", strings.Join(group.packages, ", "))
		if err := p.runBrew(ctx, settings, group.selector != "--formula", selectionArgs("install", group.selector, group.packages)...); err != nil {
			return nil, err
		}
	}

	emittedTap := make(map[string]bool)
	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		var changes []sdk.Change
		if i == 0 {
			for _, tap := range settings.Taps {
				key := normalizeTapName(tap.Name)
				if ch, ok := addedTaps[key]; ok && !emittedTap[key] {
					emittedTap[key] = true
					changes = append(changes, ch)
				}
			}
		}
		if item.tap != nil {
			key := normalizeTapName(item.tap.Name)
			if ch, ok := addedTaps[key]; ok && !emittedTap[key] {
				emittedTap[key] = true
				changes = append(changes, ch)
			}
		}
		changes = append(changes, packageChanges(item.packages, "installed")...)
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusInstalled,
			Changes: changes,
		})
	}
	return results, nil
}

func (p *BrewPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBrewSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	uniqueTaps, err := collectUniqueTaps(settings.Taps, resolved)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return plannedInstallResults(resolved, uniqueTaps), nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, len(resolved))
	var missingItems []BrewItem
	var missingIdx []int

	for i, item := range resolved {
		installed, version, err := p.arePackagesInstalled(ctx, settings, item.selector, item.packages)
		if err != nil {
			return nil, err
		}
		if installed {
			results[i] = sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusAlreadyInstalled,
				Version: version,
			}
		} else {
			missingItems = append(missingItems, items[i])
			missingIdx = append(missingIdx, i)
		}
	}

	if len(missingItems) == 0 {
		if len(settings.Taps) > 0 {
			added, err := p.ensureTaps(ctx, cc, settings, nil)
			if err != nil {
				return nil, err
			}
			// Report the taps this call added on the first result, as install does.
			for _, tap := range settings.Taps {
				if ch, ok := added[normalizeTapName(tap.Name)]; ok && len(results) > 0 {
					results[0].Changes = append(results[0].Changes, ch)
					delete(added, normalizeTapName(tap.Name))
				}
			}
		}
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
	if err := validateBrewSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := resolveBrewItems(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		settingsTapSet := make(map[string]bool, len(settings.Taps))
		for _, t := range settings.Taps {
			settingsTapSet[normalizeTapName(t.Name)] = true
		}
		emittedTap := make(map[string]bool)
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			changes := packageChanges(item.packages, "remove")
			if item.tap != nil {
				key := normalizeTapName(item.tap.Name)
				if !settingsTapSet[key] && !emittedTap[key] {
					emittedTap[key] = true
					changes = append(changes, tapChange(*item.tap, "remove", ""))
				}
			}
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: changes,
			})
		}
		return results, nil
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}

	probeCache := make(map[string]bool)
	itemRemoved := make([]map[string]bool, len(resolved))
	var toRemove []resolvedBrewItem
	for i, item := range resolved {
		removedSet := make(map[string]bool)
		var installedPkgs []string
		for _, pkg := range item.packages {
			key := item.selector + "\x00" + pkg
			installed, cached := probeCache[key]
			if !cached {
				var probeErr error
				installed, probeErr = p.isPackageInstalled(ctx, settings, item.selector, pkg)
				if probeErr != nil {
					return nil, probeErr
				}
				probeCache[key] = installed
			}
			if installed {
				removedSet[pkg] = true
				installedPkgs = append(installedPkgs, pkg)
			} else {
				fmt.Printf("Package %s is not installed, skipping\n", pkg)
			}
		}
		itemRemoved[i] = removedSet
		if len(installedPkgs) > 0 {
			toRemove = append(toRemove, resolvedBrewItem{
				id:       item.id,
				selector: item.selector,
				packages: installedPkgs,
				tap:      item.tap,
			})
		}
	}

	for _, group := range groupBySelector(toRemove) {
		cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(group.packages, ", ")), 50)
		fmt.Printf("Removing packages: %s\n", strings.Join(group.packages, ", "))
		if err := p.runBrew(ctx, settings, group.selector != "--formula", selectionArgs("uninstall", group.selector, group.packages)...); err != nil {
			return nil, err
		}
	}

	tapChanges, cleanupErr := p.cleanupOwnedTaps(ctx, cc, settings, resolved)

	emittedTap := make(map[string]bool)
	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		changes := make([]sdk.Change, 0, len(item.packages)+1)
		for _, pkg := range item.packages {
			if itemRemoved[i][pkg] {
				changes = append(changes, sdk.Change{
					Kind:   "package",
					Action: "removed",
					Name:   pkg,
				})
			} else {
				changes = append(changes, sdk.Change{
					Kind:   "package",
					Action: "skipped",
					Name:   pkg,
					Detail: map[string]any{"reason": "not installed"},
				})
			}
		}
		if item.tap != nil {
			key := normalizeTapName(item.tap.Name)
			if ch, ok := tapChanges[key]; ok && !emittedTap[key] {
				emittedTap[key] = true
				changes = append(changes, ch)
			}
		}
		status := sdk.StatusRemoved
		if len(itemRemoved[i]) == 0 && !hasRemovedChange(changes) {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  status,
			Changes: changes,
		})
	}
	if cleanupErr != nil {
		return results, cleanupErr
	}
	return results, nil
}

func (p *BrewPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBrewSettings(settings); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("update takes no arguments; use upgrade to upgrade packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "brew", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	fmt.Println("Updating package repositories...")
	if err := p.runBrew(ctx, settings, false, "update"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "brew", Status: sdk.StatusUpgraded}}, nil
}

func (p *BrewPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBrewSettings(settings); err != nil {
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
		if err := p.runBrew(ctx, settings, selector != "--formula", selectionArgs("upgrade", selector, nil)...); err != nil {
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
		if err := p.runBrew(ctx, settings, group.selector != "--formula", selectionArgs("upgrade", group.selector, group.packages)...); err != nil {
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
	if err := validateBrewSettings(settings); err != nil {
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
		installed, version, err := p.arePackagesInstalled(ctx, settings, item.selector, item.packages)
		if err != nil {
			return results, err
		}
		status := sdk.StatusInstalled
		if !installed {
			status = sdk.StatusNotInstalled
			version = ""
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  status,
			Version: version,
		})
	}
	return results, nil
}

func (p *BrewPlugin) isPackageInstalled(ctx context.Context, settings BrewSettings, selector, pkg string) (bool, error) {
	found, _, err := p.packageVersion(ctx, settings, selector, pkg)
	return found, err
}

func (p *BrewPlugin) packageVersion(ctx context.Context, settings BrewSettings, selector, pkg string) (bool, string, error) {
	selectors := []string{selector}
	if selector == "" {
		selectors = []string{"--formula", "--cask"}
	}
	for _, kind := range selectors {
		found, version, err := p.listed(ctx, settings, kind, pkg)
		if err != nil {
			return false, "", err
		}
		if found {
			return true, version, nil
		}
	}
	return false, "", nil
}

func (p *BrewPlugin) arePackagesInstalled(ctx context.Context, settings BrewSettings, selector string, packages []string) (bool, string, error) {
	version := ""
	for _, pkg := range packages {
		installed, v, err := p.packageVersion(ctx, settings, selector, pkg)
		if err != nil {
			return false, "", err
		}
		if !installed {
			return false, "", nil
		}
		if len(packages) == 1 {
			version = v
		}
	}
	return true, version, nil
}

// caskToken returns the bare cask token (last path segment) for a tap-qualified
// name (user/tap/token), or pkg unchanged for an unqualified name. Homebrew's
// `brew list --versions --cask` looks up operands under Caskroom by token, so
// tap-qualified operands always report absent there.
func caskToken(pkg string) string {
	if _, qualified := extractPackageTap(pkg); qualified {
		if idx := strings.LastIndex(pkg, "/"); idx >= 0 {
			return pkg[idx+1:]
		}
	}
	return pkg
}

// parseBrewListedVersion extracts the installed version from `brew list --versions`
// output, whose lines read "<name> <version>[ <version>...]". When more than
// one keg version is listed on the line, `brew list --versions` does not
// promise order or say which keg is linked, so return "" and let status fall
// back to the binary.
func parseBrewListedVersion(output, pkg string) string {
	want := caskToken(pkg)
	fallback := ""
	fallbackAmbiguous := false
	for line := range strings.Lines(output) {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasSuffix(fields[0], ":") {
			continue
		}
		if strings.EqualFold(fields[0], want) || strings.EqualFold(fields[0], pkg) {
			if len(fields) != 2 {
				return ""
			}
			return fields[1]
		}
		if fallback == "" && !fallbackAmbiguous {
			if len(fields) == 2 {
				fallback = fields[1]
			} else {
				fallbackAmbiguous = true
			}
		}
	}
	return fallback
}

func (p *BrewPlugin) listed(ctx context.Context, settings BrewSettings, selector, pkg string) (bool, string, error) {
	queryPkg := pkg
	if selector == "--cask" {
		queryPkg = caskToken(pkg)
	}
	var stdout, stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *userScope,
		Name:      p.brew,
		Args:      []string{"list", "--versions", selector, queryPkg},
		Env:       brewSettingsEnv(settings, false, false),
	}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if err == nil {
		_, _ = os.Stdout.Write(stdout.Bytes())
		return true, parseBrewListedVersion(stdout.String(), pkg), nil
	}
	var exitErr *exec.ExitError
	// Homebrew uses status 1 both for absence and for failures; only a silent
	// status 1 means the query ran and found nothing.
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.TrimSpace(stderr.String()) == "" {
		return false, "", nil
	}
	_, _ = os.Stderr.Write(stderr.Bytes())
	return false, "", fmt.Errorf("homebrew query failed for %q: %w", pkg, err)
}

func (p *BrewPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateBrewSettings(settings); err != nil {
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

	if err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *userScope,
		Name:      p.brew,
		Args:      []string{"search", searchTerm},
		Env:       brewSettingsEnv(settings, false, false),
	}, sdk.OperationIO{Stdout: os.Stdout, Stderr: os.Stderr}); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *BrewPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := validateBrewSettings(settings); err != nil {
		return nil, err
	}
	if err := p.ensureBrew(); err != nil {
		return nil, err
	}
	if err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *userScope,
		Name:      p.brew,
		Args:      []string{"list"},
		Env:       brewSettingsEnv(settings, false, false),
	}, sdk.OperationIO{Stdout: os.Stdout, Stderr: os.Stderr}); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "brew", Status: sdk.StatusInstalled}}, nil
}

func (p *BrewPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []BrewItem, settings BrewSettings) (sdk.Description, error) {
	if err := validateBrewSettings(settings); err != nil {
		return sdk.Description{}, err
	}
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
		uniqueTaps, err := collectUniqueTaps(settings.Taps, resolved)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, tap := range uniqueTaps {
			detail := fmt.Sprintf("Add Homebrew tap %s", tap.Name)
			if tap.URL != "" {
				detail = fmt.Sprintf("Add Homebrew tap %s (%s)", tap.Name, tap.URL)
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionRepository,
				Target: tap.Name,
				Scope:  sdk.ScopeUser,
				Detail: detail,
			})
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
		settingsTapSet := make(map[string]bool, len(settings.Taps))
		for _, t := range settings.Taps {
			settingsTapSet[normalizeTapName(t.Name)] = true
		}
		seen := make(map[string]bool)
		for _, item := range resolved {
			if item.tap == nil {
				continue
			}
			key := normalizeTapName(item.tap.Name)
			if settingsTapSet[key] || seen[key] {
				continue
			}
			seen[key] = true
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionRepository,
				Target: item.tap.Name,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Remove DevEx-owned Homebrew tap %s if unused", item.tap.Name),
			})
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

func hasRemovedChange(changes []sdk.Change) bool {
	for _, ch := range changes {
		if ch.Action == "removed" {
			return true
		}
	}
	return false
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

// runBrew disables Homebrew's prompts and forwards configured Homebrew
// environment variables for DevEx's mutating operations.
func (p *BrewPlugin) runBrew(ctx context.Context, settings BrewSettings, includeCaskOpts bool, args ...string) error {
	return sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *userScope,
		Name:      p.brew,
		Args:      args,
		Env:       brewSettingsEnv(settings, true, includeCaskOpts),
	}, sdk.OperationIO{Stdout: os.Stdout, Stderr: os.Stderr})
}

//go:embed metadata.yaml
var metadataYAML []byte
