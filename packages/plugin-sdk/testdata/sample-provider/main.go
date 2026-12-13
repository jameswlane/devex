package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "0.1.0" // Overridden at release time via -ldflags "-X main.version=..."

var validPackageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]*$`)

var userScope = &sdk.OperationPrivilege{Scope: sdk.ScopeUser}

// SampleItem is the per-item payload for a catalog option using `provider: sample`.
type SampleItem struct {
	sdk.PackagesItem
	Channel   string `json:"channel,omitempty" devex:"enum=stable|beta,description=Release channel to install from"`
	SourceURL string `json:"source_url,omitempty" devex:"source=url,description=Optional mirror URL for package downloads"`
}

func (i SampleItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i SampleItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return ""
}

// SampleSettings is the plugin-wide configuration block under `plugins.package-manager-sample`.
type SampleSettings struct {
	sdk.SettingsBase
	Mirror     string `json:"mirror,omitempty" devex:"source=url,description=Default mirror URL for package downloads"`
	Token      string `json:"token,omitempty" devex:"secret,description=Authentication token for private mirrors"`
	InstallDir string `json:"install_dir,omitempty" devex:"description=Directory where installed package markers are stored"`
}

type packageRecord struct {
	Package string `json:"package"`
	Channel string `json:"channel"`
	Source  string `json:"source,omitempty"`
}

// NewSampleProvider builds the protocol v2 provider for package-manager-sample.
func NewSampleProvider() *sdk.Provider[SampleItem, SampleSettings] {
	info := sdk.PluginInfo{
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-sample",
		Version:     version,
		Description: "Sample provider plugin demonstrating protocol v2, schemas, and roles",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"sample", "example", "package-manager"},
		Provides:    []string{"sample"},
		Roles:       []string{"sample-tools"},
		Requires:    []string{},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure packages are installed",
				Usage:       "Install any requested packages not already present",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages",
				Usage:       "Install one or more packages",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages",
				Usage:       "Remove one or more installed packages",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether packages are installed",
				Usage:       "Report per-item installed or not_installed status",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade installed packages",
				Usage:       "Upgrade requested packages or all installed packages",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed packages",
				Usage:       "List packages currently installed by this provider",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned changes without mutating state",
				Usage:       "Return planned actions for install or ensure-installed",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for items and settings",
				Usage:       "Return the generated item and settings schemas",
				Privilege:   userScope,
			},
		},
	}

	p := sdk.NewProvider[SampleItem, SampleSettings](info)
	p.Handle(sdk.CommandEnsureInstalled, handleEnsureInstalled)
	p.Handle(sdk.CommandInstall, handleInstall)
	p.Handle(sdk.CommandUninstall, handleUninstall)
	p.Handle(sdk.CommandIsInstalled, handleIsInstalled)
	p.Handle(sdk.CommandUpgrade, handleUpgrade)
	p.Handle(sdk.CommandList, handleList)
	p.HandleDescribe(handleDescribe)
	return p
}

func markerDir(settings SampleSettings) string {
	if dir := strings.TrimSpace(settings.InstallDir); dir != "" {
		return dir
	}
	return filepath.Join(sdk.PathsForHome("").State, "sample-packages")
}

func markerPath(dir, pkg string) string {
	return filepath.Join(dir, pkg+".json")
}

func validateItems(items []SampleItem) error {
	if len(items) == 0 {
		return errors.New("no packages specified")
	}
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return errors.New("item specifies no packages")
		}
		if item.Channel != "" && item.Channel != "stable" && item.Channel != "beta" {
			return fmt.Errorf("invalid channel %q: must be stable or beta", item.Channel)
		}
		for _, pkg := range pkgs {
			if !validPackageName.MatchString(pkg) || strings.Contains(pkg, "..") {
				return fmt.Errorf("invalid package name %q", pkg)
			}
		}
	}
	return nil
}

func effectiveChannel(item SampleItem) string {
	if item.Channel != "" {
		return item.Channel
	}
	return "stable"
}

func effectiveSource(item SampleItem, settings SampleSettings) string {
	if item.SourceURL != "" {
		return item.SourceURL
	}
	return settings.Mirror
}

func isPackagePresent(dir, pkg string) (bool, error) {
	_, err := os.Stat(markerPath(dir, pkg))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func writeMarker(dir string, rec packageRecord) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create marker directory: %w", err)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("encode marker: %w", err)
	}
	return os.WriteFile(markerPath(dir, rec.Package), append(data, '\n'), 0o600)
}

func handleInstall(ctx context.Context, cc *sdk.CommandContext, items []SampleItem, settings SampleSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateItems(items); err != nil {
		return nil, err
	}
	dir := markerDir(settings)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		pkgs := item.effectivePackages()
		ch := effectiveChannel(item)
		src := effectiveSource(item, settings)
		changes := make([]sdk.Change, 0, len(pkgs))
		for _, pkg := range pkgs {
			if cc.Options.DryRun {
				changes = append(changes, sdk.Change{Kind: "package", Action: "install", Name: pkg})
				continue
			}
			cc.Progress(item.itemID(), fmt.Sprintf("Installing %s (%s)", pkg, ch), 50)
			if err := writeMarker(dir, packageRecord{Package: pkg, Channel: ch, Source: src}); err != nil {
				return results, err
			}
			changes = append(changes, sdk.Change{Kind: "package", Action: "installed", Name: pkg, Version: ch})
		}
		status := sdk.StatusInstalled
		if cc.Options.DryRun {
			status = sdk.StatusPlanned
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  status,
			Version: ch,
			Changes: changes,
		})
	}
	return results, nil
}

func handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []SampleItem, settings SampleSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return []sdk.Result{{Item: "sample", Status: sdk.StatusAlreadyInstalled}}, nil
	}
	if err := validateItems(items); err != nil {
		return nil, err
	}
	dir := markerDir(settings)
	results := make([]sdk.Result, len(items))
	var missing []SampleItem
	var missingIdx []int
	for i, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			present, err := isPackagePresent(dir, pkg)
			if err != nil {
				return nil, err
			}
			if !present {
				allPresent = false
				break
			}
		}
		if allPresent {
			results[i] = sdk.Result{Item: item.itemID(), Status: sdk.StatusAlreadyInstalled}
		} else {
			missing = append(missing, item)
			missingIdx = append(missingIdx, i)
		}
	}
	if len(missing) == 0 {
		return results, nil
	}
	installed, err := handleInstall(ctx, cc, missing, settings)
	if err != nil {
		return nil, err
	}
	for j, idx := range missingIdx {
		results[idx] = installed[j]
	}
	return results, nil
}

func handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []SampleItem, settings SampleSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateItems(items); err != nil {
		return nil, err
	}
	dir := markerDir(settings)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			present, err := isPackagePresent(dir, pkg)
			if err != nil {
				return results, err
			}
			if !present {
				allPresent = false
				break
			}
		}
		status := sdk.StatusInstalled
		if !allPresent {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{Item: item.itemID(), Status: status})
	}
	return results, nil
}

func handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []SampleItem, settings SampleSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateItems(items); err != nil {
		return nil, err
	}
	dir := markerDir(settings)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		pkgs := item.effectivePackages()
		var changes []sdk.Change
		removedAny := false
		for _, pkg := range pkgs {
			if cc.Options.DryRun {
				changes = append(changes, sdk.Change{Kind: "package", Action: "remove", Name: pkg})
				continue
			}
			present, err := isPackagePresent(dir, pkg)
			if err != nil {
				return results, err
			}
			if !present {
				continue
			}
			if err := os.Remove(markerPath(dir, pkg)); err != nil {
				return results, err
			}
			removedAny = true
			changes = append(changes, sdk.Change{Kind: "package", Action: "removed", Name: pkg})
		}
		status := sdk.StatusRemoved
		switch {
		case cc.Options.DryRun:
			status = sdk.StatusPlanned
		case !removedAny:
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{Item: item.itemID(), Status: status, Changes: changes})
	}
	return results, nil
}

func handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []SampleItem, settings SampleSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		if cc.Options.DryRun {
			return []sdk.Result{{Item: "sample", Status: sdk.StatusPlanned}}, nil
		}
		return []sdk.Result{{Item: "sample", Status: sdk.StatusUpgraded}}, nil
	}
	if err := validateItems(items); err != nil {
		return nil, err
	}
	dir := markerDir(settings)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		ch := effectiveChannel(item)
		src := effectiveSource(item, settings)
		var changes []sdk.Change
		for _, pkg := range item.effectivePackages() {
			if cc.Options.DryRun {
				changes = append(changes, sdk.Change{Kind: "package", Action: "upgrade", Name: pkg})
				continue
			}
			if err := writeMarker(dir, packageRecord{Package: pkg, Channel: ch, Source: src}); err != nil {
				return results, err
			}
			changes = append(changes, sdk.Change{Kind: "package", Action: "upgraded", Name: pkg, Version: ch})
		}
		status := sdk.StatusUpgraded
		if cc.Options.DryRun {
			status = sdk.StatusPlanned
		}
		results = append(results, sdk.Result{Item: item.itemID(), Status: status, Version: ch, Changes: changes})
	}
	return results, nil
}

func handleList(ctx context.Context, _ *sdk.CommandContext, _ []SampleItem, settings SampleSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := markerDir(settings)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, strings.TrimSuffix(entry.Name(), ".json"))
		}
	}
	sort.Strings(names)
	data, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "sample", Status: sdk.StatusInstalled, Data: data}}, nil
}

func handleDescribe(ctx context.Context, _ *sdk.CommandContext, targetCommand string, items []SampleItem, settings SampleSettings) (sdk.Description, error) {
	if err := ctx.Err(); err != nil {
		return sdk.Description{}, err
	}
	if targetCommand != sdk.CommandInstall && targetCommand != sdk.CommandEnsureInstalled {
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	changes := sdk.NewChanges(true)
	dir := markerDir(settings)
	for _, item := range items {
		src := effectiveSource(item, settings)
		for _, pkg := range item.effectivePackages() {
			present, err := isPackagePresent(dir, pkg)
			if err != nil {
				return sdk.Description{}, err
			}
			if targetCommand == sdk.CommandEnsureInstalled && present {
				continue
			}
			if src != "" {
				changes.Download(sdk.PlannedDownload{URL: src})
			}
			_ = changes.Do(sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("install from %s channel", effectiveChannel(item)),
			}, nil)
		}
	}
	return changes.Description("package-manager-sample", targetCommand, nil), nil
}

func main() {
	sdk.Serve(NewSampleProvider())
}
