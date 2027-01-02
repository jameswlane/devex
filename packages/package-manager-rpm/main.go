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
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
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
	sdk.DownloadItemBase `devex:"operands=install:url|ensure-installed:url|upgrade:url"`
	URL                  string                   `json:"url,omitempty" devex:"source=url,description=HTTPS address of a signed RPM"`
	Verification         sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Additional checks for one signed RPM"`
}

func (i RpmItem) uninstallNames() []string {
	command, _ := i.Options["uninstall_command"].(string)
	return strings.Fields(command)
}

func (i RpmItem) queryPackages() []string {
	if names := i.uninstallNames(); len(names) > 0 {
		return names
	}
	return i.effectivePackages()
}

func (i RpmItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.URL != "" {
		return []string{i.URL}
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i RpmItem) itemID() string {
	return rpm.ItemID(i.ID, i.Packages, i.URL)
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
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure signed RPM packages are installed",
				Usage:       "Verify local or HTTPS RPMs and install missing packages",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install package files using RPM",
				Usage:       "Verify the trusted RPM signature and configured checks for local .rpm files or HTTPS downloads before installation; dependencies are not resolved",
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
				Description: "Upgrade from signed RPM files",
				Usage:       "Verify local or HTTPS RPMs before upgrading",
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
	prov.Handle(sdk.CommandEnsureInstalled, p.handleInstall)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandUpgrade, p.handleInstall)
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
		if item.URL != "" && len(item.Packages) == 0 && len(item.uninstallNames()) == 0 {
			return nil, fmt.Errorf("cannot query a remote RPM file; set uninstall_command to the package name")
		}
		pkgs := item.queryPackages()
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

func (i RpmItem) RPMItem() rpm.InstallItem {
	return rpm.InstallItem{ID: i.itemID(), Packages: i.effectivePackages(), URL: i.URL, Verification: i.Verification, Options: i.Options}
}

func installFiles(items []RpmItem) (rpm.Files, error) {
	sources, files, err := rpm.InstallPackages(items)
	if err != nil {
		return nil, err
	}
	for _, source := range sources {
		if !rpm.IsFile(source) {
			return nil, fmt.Errorf("%q is not an .rpm file; use dnf or zypper to install by name", source)
		}
	}
	return files, nil
}

// A catalog ID alone is not evidence of the package's RPM NAME.
func (i RpmItem) hasQueryName() bool {
	return len(i.uninstallNames()) > 0 ||
		(i.URL != "" && len(i.Packages) == 1 && !rpm.IsFile(i.Packages[0]))
}

// Check known names before requiring a local file or network access. For
// unknown names we can only query the NAME tag after verifying the file.
func (p *RpmPlugin) pendingFiles(ctx context.Context, items []RpmItem, ensure bool) (rpm.Files, map[int]bool, error) {
	if !ensure || len(items) == 0 {
		files, err := installFiles(items)
		return files, nil, err
	}
	var pending []RpmItem
	installed := make(map[int]bool)
	for n, item := range items {
		if item.hasQueryName() && (item.URL == "" || len(item.Packages) <= 1) {
			present, err := p.allInstalled(ctx, item, nil)
			if err != nil {
				return nil, nil, err
			}
			if present {
				installed[n] = true
				continue
			}
		}
		pending = append(pending, item)
	}
	if len(pending) == 0 {
		return nil, installed, nil
	}
	files, err := installFiles(pending)
	return files, installed, err
}

func (p *RpmPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ensure := cc.Request.Command == sdk.CommandEnsureInstalled && !cc.Options.DryRun
	files, installed, err := p.pendingFiles(ctx, items, ensure)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	operation, status, action := sdk.CommandInstall, sdk.StatusInstalled, "installed"
	if cc.Request.Command == sdk.CommandUpgrade {
		operation, status, action = sdk.CommandUpgrade, sdk.StatusUpgraded, "upgraded"
	}
	if cc.Options.DryRun {
		status, action = sdk.StatusPlanned, operation
	} else {
		if !p.IsAvailable() {
			return nil, fmt.Errorf("rpm is not available on this system; this plugin requires an RPM-based distribution")
		}
		if err := files.Prepare(ctx, sdk.FetchOptionsFrom(cc)); err != nil {
			return nil, err
		}
	}
	results := make([]sdk.Result, 0, len(items))
	var paths []string
	for n, item := range items {
		if installed[n] {
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusAlreadyInstalled})
			continue
		}
		sources := item.RPMItem().Sources()
		if !cc.Options.DryRun {
			staged := files.Paths(sources)
			if ensure && !item.hasQueryName() {
				present, err := p.allInstalled(ctx, item, staged)
				if err != nil {
					return nil, err
				}
				if present {
					results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusAlreadyInstalled})
					continue
				}
			}
			paths = append(paths, staged...)
		}
		results = append(results, sdk.Result{Item: item.itemID(), Status: status, Changes: files.Changes(sources, action)})
	}
	if len(paths) == 0 {
		return results, nil
	}
	var stderr bytes.Buffer
	err = p.runWithIO(ctx, operation, os.Stdout, io.MultiWriter(os.Stderr, &stderr), nil, append([]string{"--" + operation, "--nomanifest"}, paths...)...)
	if err != nil {
		if strings.Contains(stderr.String(), "Failed dependencies") {
			return nil, fmt.Errorf("rpm does not resolve dependencies; use dnf or zypper to install them (for example, dnf install ./file.rpm): %w", err)
		}
		return nil, err
	}
	return results, nil
}

func (p *RpmPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectRPMItems(items)
	if err != nil {
		return nil, err
	}
	for i, pkg := range packages {
		packages[i], err = p.packageName(ctx, pkg)
		if err != nil {
			return nil, err
		}
	}
	status, action := sdk.StatusPlanned, "remove"
	if !cc.Options.DryRun {
		cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 50)
		fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

		if err := p.run(ctx, sdk.CommandUninstall, append([]string{"--erase"}, packages...)...); err != nil {
			return nil, err
		}
		status, action = sdk.StatusRemoved, "removed"
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		count := len(item.queryPackages())
		results = append(results, sdk.Result{Item: item.itemID(), Status: status, Changes: packageChanges(packages[:count], action)})
		packages = packages[count:]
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
	case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade:
		files, err := installFiles(items)
		if err != nil {
			return sdk.Description{}, err
		}
		action := "Install"
		if targetCommand == sdk.CommandUpgrade {
			action = "Upgrade"
		}
		for _, item := range items {
			for _, source := range item.RPMItem().Sources() {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionPackage, Target: source, Scope: sdk.ScopeSystem, Detail: action + " RPM " + source})
			}
		}
		files.Describe(&desc)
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
