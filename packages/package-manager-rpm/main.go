package main

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// RPM installs package files and queries the local database only; repository
// operations belong to a front end such as dnf or zypper.
const (
	errUpdateUnsupported = "rpm has no repositories to refresh; use the dnf or zypper plugin to update repositories"
	errSearchUnsupported = "rpm cannot search repositories; use the dnf or zypper plugin to search, or list to query installed packages"
)

// RpmItem is the per-item payload accepted by the RPM plugin.
type RpmItem struct {
	sdk.PackagesItem
}

func (i RpmItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i RpmItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return ""
}

// RpmSettings holds provider-wide settings for RPM commands.
type RpmSettings struct{}

// RpmPlugin implements the RPM package manager over plugin protocol v2.
type RpmPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[RpmItem, RpmSettings]
}

// NewRpmPlugin creates a new RPM plugin wired for protocol v2.
func NewRpmPlugin() *RpmPlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-rpm",
		Version:     version,
		Description: "RPM package manager",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"rpm", "redhat", "linux"},
		Provides:    []string{"rpm"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure local RPM package files are installed",
				Usage:       "Install any requested local .rpm files not already present",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install package files using RPM",
				Usage:       "Install one or more local .rpm files (rpm --install --nomanifest); dependencies are not resolved",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether requested packages are installed",
				Usage:       "Check installed packages by name (rpm --query)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using RPM",
				Usage:       "Remove one or more installed packages (rpm --erase)",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade local RPM package files",
				Usage:       "Upgrade one or more local .rpm files (rpm --upgrade --nomanifest)",
				Privilege:   system,
			},
			{
				Name:        "update",
				Description: "Update package repositories (unsupported)",
				Usage:       "Unsupported: rpm has no repositories; use dnf or zypper",
				Privilege:   user,
			},
			{
				Name:        "search",
				Description: "Search for packages (unsupported)",
				Usage:       "Unsupported: rpm has no repository search; use dnf or zypper",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List installed packages (rpm --query --all)",
				Privilege:   user,
			},
		},
	}

	plugin := &RpmPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "rpm"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *RpmPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[RpmItem, RpmSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *RpmPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *RpmPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectRPMItems(items []RpmItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	var all []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("invalid package name: %q", "")
		}
		for _, pkg := range pkgs {
			if strings.TrimSpace(pkg) == "" || strings.HasPrefix(pkg, "-") {
				return nil, fmt.Errorf("invalid package name: %q", pkg)
			}
			all = append(all, pkg)
		}
	}
	return all, nil
}

func (p *RpmPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := collectRPMItems(items)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if err := validateRPMFile(file); err != nil {
			return nil, err
		}
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(files, ", ")), 50)
	fmt.Printf("Installing packages: %s\n", strings.Join(files, ", "))

	var stderr bytes.Buffer
	err = p.runWithIO(ctx, sdk.CommandInstall, os.Stdout, io.MultiWriter(os.Stderr, &stderr), nil, append([]string{"--install", "--nomanifest"}, files...)...)
	if err != nil {
		if strings.Contains(stderr.String(), "Failed dependencies") {
			return nil, fmt.Errorf("rpm does not resolve dependencies; use dnf or zypper to install them (for example, dnf install ./file.rpm): %w", err)
		}
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: packageChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *RpmPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []RpmItem, settings RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := collectRPMItems(items)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if err := validateRPMFile(file); err != nil {
			return nil, err
		}
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	results := make([]sdk.Result, len(items))
	var missingItems []RpmItem
	var missingIdx []int

	for i, item := range items {
		allInstalled := true
		for _, file := range item.effectivePackages() {
			var nameOut bytes.Buffer
			if err := p.runWithIO(ctx, sdk.CommandIsInstalled, &nameOut, io.Discard, []string{"LC_ALL=C"}, "--query", "--package", "--nomanifest", "--noglob", "--queryformat", "%{NAME}", file); err != nil {
				return nil, err
			}
			pkgName := strings.TrimSpace(nameOut.String())
			if pkgName == "" {
				allInstalled = false
				break
			}
			installed, err := p.checkSingleInstalled(ctx, pkgName)
			if err != nil {
				return nil, err
			}
			if !installed {
				allInstalled = false
				break
			}
		}
		if allInstalled {
			results[i] = sdk.Result{Item: item.itemID(), Status: sdk.StatusAlreadyInstalled}
		} else {
			missingItems = append(missingItems, item)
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

func (p *RpmPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := collectRPMItems(items)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if err := validateRPMFile(file); err != nil {
			return nil, err
		}
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.effectivePackages(), "upgrade"),
			})
		}
		return results, nil
	}

	var stderr bytes.Buffer
	err = p.runWithIO(ctx, sdk.CommandUpgrade, os.Stdout, io.MultiWriter(os.Stderr, &stderr), nil, append([]string{"--upgrade", "--nomanifest"}, files...)...)
	if err != nil {
		if strings.Contains(stderr.String(), "Failed dependencies") {
			return nil, fmt.Errorf("rpm does not resolve dependencies; use dnf or zypper to install them (for example, dnf install ./file.rpm): %w", err)
		}
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusUpgraded,
			Changes: packageChanges(item.effectivePackages(), "upgraded"),
		})
	}
	return results, nil
}

func validateRPMFile(file string) error {
	if strings.Contains(file, "://") {
		return fmt.Errorf("remote RPM URLs are not supported: %q; download and verify the file yourself, then pass its local path, or use dnf or zypper to install URLs", file)
	}
	if !strings.HasSuffix(strings.ToLower(file), ".rpm") {
		return fmt.Errorf("rpm installs package files, not repository packages: %q is not an .rpm file; use the dnf or zypper plugin to install by name", file)
	}
	info, err := os.Stat(file)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("RPM package file %q does not exist; pass an existing local .rpm file", file)
		}
		return fmt.Errorf("cannot access RPM package file %q: %w", file, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("RPM package file %q is not a regular file; pass a local .rpm file", file)
	}
	return nil
}

func (p *RpmPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectRPMItems(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	for i, pkg := range packages {
		packages[i], err = p.packageName(ctx, pkg)
		if err != nil {
			return nil, err
		}
	}
	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 50)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, sdk.CommandUninstall, append([]string{"--erase"}, packages...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: packageChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *RpmPlugin) handleUpdate(ctx context.Context, _ *sdk.CommandContext, _ []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s", errUpdateUnsupported)
}

func (p *RpmPlugin) handleSearch(ctx context.Context, _ *sdk.CommandContext, _ []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s", errSearchUnsupported)
}

func (p *RpmPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, sdk.CommandList, "--query", "--all"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "rpm", Status: sdk.StatusInstalled}}, nil
}

func (p *RpmPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []RpmItem, _ RpmSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-rpm",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		files, err := collectRPMItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, file := range files {
			if err := validateRPMFile(file); err != nil {
				return sdk.Description{}, err
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: file,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install local RPM file %s", file),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		files, err := collectRPMItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, file := range files {
			if err := validateRPMFile(file); err != nil {
				return sdk.Description{}, err
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: file,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Upgrade local RPM file %s", file),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectRPMItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Erase RPM package %s", pkg),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes rpm with the privilege advertised for operation.
func (p *RpmPlugin) run(ctx context.Context, operation string, args ...string) error {
	return p.runWithIO(ctx, operation, os.Stdout, os.Stderr, nil, args...)
}

// runWithIO is run with caller-supplied output streams and extra environment.
func (p *RpmPlugin) runWithIO(ctx context.Context, operation string, stdout, stderr io.Writer, env []string, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), sdk.Request{Command: operation})
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", operation)
	}
	if !p.IsAvailable() {
		return fmt.Errorf("rpm is not available on this system; this plugin requires an RPM-based distribution")
	}
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: *privilege, Name: "rpm", Args: args, Env: env}, sdk.OperationIO{Stdin: os.Stdin, Stdout: stdout, Stderr: stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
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
	sdk.Serve(NewRpmPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
