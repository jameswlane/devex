package main

import (
	"context"
	_ "embed"
	"fmt"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

var version = "dev"

const backendUnavailable = "no yum or dnf executable found on PATH; package-manager-yum supports RHEL/CentOS 7 with yum and RHEL 8+, Rocky Linux, and AlmaLinux with yum or the dnf-compatible alias"

// YumItem is the per-item payload accepted by the YUM plugin.
type YumItem struct {
	sdk.PackagesItem `devex:"operands=install:url|ensure-installed:url|upgrade:url|add-repository:url"`

	RepoID       string                   `json:"repo_id,omitempty" devex:"description=Expected repository ID for status checks"`
	Verification sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Additional checks for one signed RPM file or HTTPS download"`
	URL          string                   `json:"url,omitempty" devex:"source=url"`
	Query        string                   `json:"query,omitempty"`
}

func (i YumItem) effectivePackages() []string {
	packages := i.Packages
	if len(packages) == 0 && i.ID != "" {
		packages = []string{i.ID}
	}
	specs := make([]string, len(packages))
	for n, pkg := range packages {
		specs[n] = nativeSpec(pkg)
	}
	return specs
}

func (i YumItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	if i.URL != "" {
		return i.URL
	}
	return i.Query
}

// YumSettings holds provider-wide settings for YUM commands.
type YumSettings struct {
	NonInteractive bool   `json:"non_interactive,omitempty"`
	URL            string `json:"url,omitempty" devex:"source=url"`
	Query          string `json:"query,omitempty"`
}

// YumPlugin implements the YUM package manager over plugin protocol v2.
type YumPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[YumItem, YumSettings]
	lookPath func(string) (string, error)
}

// NewYumPlugin creates a new YUM plugin wired for protocol v2.
func NewYumPlugin() *YumPlugin {
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-yum",
		Version:     version,
		Description: "YUM package manager for legacy RHEL/CentOS, with a DNF-compatible fallback",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"yum", "dnf", "rhel", "centos", "rocky", "almalinux", "linux"},
		Provides:    []string{"yum"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed using YUM"},
			{Name: sdk.CommandInstall, Description: "Install packages using YUM", Usage: "Install repository packages or signed RPMs from local files or HTTPS after verification"},
			{Name: sdk.CommandUninstall, Description: "Uninstall packages using YUM", Usage: "Remove one or more packages from the system"},
			{Name: sdk.CommandIsInstalled, Description: "Check whether requested RPM packages are installed"},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages"},
			{Name: sdk.CommandList, Description: "List installed packages", Usage: "List installed packages in YUM's human-readable format"},
			{Name: "update", Description: "Update package repositories", Usage: "Refresh package repository metadata with makecache"},
			{Name: "search", Description: "Search for packages", Usage: "Search for packages by name or description"},
			{Name: "add-repository", Description: "Add a repository from an HTTPS .repo URL"},
		},
	}

	plugin := &YumPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "yum"),
		lookPath:             exec.LookPath,
	}
	plugin.initProvider(info)
	return plugin
}

func (p *YumPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[YumItem, YumSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageItemQuery(sdk.CommandRepositoryStatus, "Check package origin against distribution and declared repositories", p.repositoryStatus)

	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle("add-repository", p.handleAddRepository)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *YumPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *YumPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func (p *YumPlugin) backend() (string, error) {
	for _, executable := range []string{"yum", "dnf"} {
		if _, err := p.lookPath(executable); err == nil {
			return executable, nil
		}
	}
	return "", fmt.Errorf("%s", backendUnavailable)
}

func applyUnattended(ctx context.Context, settings YumSettings) context.Context {
	if settings.NonInteractive {
		return sdk.WithUnattended(ctx)
	}
	return ctx
}

func collectPackages(items []YumItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	var packages []string
	seen := make(map[string]bool)
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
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

// Resolve an installer's URL only for installation, leaving names available
// for queries and removal. Bind checks before collectPackages deduplicates.
func installPackages(items []YumItem) ([]string, rpm.Files, error) {
	files := rpm.Files{}
	for i := range items {
		item := &items[i]
		if item.URL != "" {
			if !strings.Contains(item.URL, "://") {
				return nil, nil, fmt.Errorf("RPM downloads require an HTTPS URL")
			}
			item.Packages = []string{item.URL}
		}
		if err := files.Add(item.effectivePackages(), item.Verification, item.Options); err != nil {
			return nil, nil, err
		}
	}
	packages, err := collectPackages(items)
	return packages, files, err
}

func (p *YumPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	packages, files, err := installPackages(items)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: files.Changes(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	backend, err := p.backend()
	if err != nil {
		return nil, err
	}
	if err := files.Prepare(ctx, sdk.FetchOptionsFrom(cc)); err != nil {
		return nil, err
	}
	packages = files.Paths(packages)
	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 50)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))
	if err := sdk.ExecCommandWithContext(ctx, true, backend, append([]string{"install", "--assumeyes"}, packages...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: files.Changes(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *YumPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	packages, _, err := installPackages(items)
	if err != nil {
		return nil, err
	}
	for _, pkg := range packages {
		if !validPackage(pkg) {
			return nil, fmt.Errorf("invalid RPM package name %q", pkg)
		}
	}
	if _, err := p.backend(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, len(items))
	var missingItems []YumItem
	var missingIdx []int

	for i, item := range items {
		allPresent := true
		for _, pkg := range item.effectivePackages() {
			installed, err := rpmIsInstalled(ctx, pkg)
			if err != nil {
				return nil, err
			}
			if !installed {
				allPresent = false
				break
			}
		}
		if allPresent {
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

func (p *YumPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	var specs []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		specs = append(specs, pkgs...)
	}
	for _, spec := range specs {
		if strings.HasPrefix(spec, "-") {
			return nil, fmt.Errorf("cannot remove package %q: package specifications must not start with '-'", spec)
		}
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
	backend, err := p.backend()
	if err != nil {
		return nil, err
	}
	// YUM and DNF can exit successfully when nothing matches, so confirm each
	// specification names an installed package or capability first.
	for _, spec := range specs {
		if err := requireInstalledMatch(ctx, spec); err != nil {
			return nil, err
		}
	}
	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(specs, ", ")), 50)
	fmt.Printf("Removing packages: %s\n", strings.Join(specs, ", "))
	// DNF 5 removes nothing for a version relation and still exits 0.
	cmdArgs := []string{"remove", "--assumeyes"}
	for _, spec := range specs {
		cmdArgs = append(cmdArgs, bareName(spec))
	}
	if err := sdk.ExecCommandWithContext(ctx, true, backend, cmdArgs...); err != nil {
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

func (p *YumPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	if len(items) == 0 {
		if cc.Options.DryRun {
			return []sdk.Result{{Item: "yum", Status: sdk.StatusPlanned}}, nil
		}
		backend, err := p.backend()
		if err != nil {
			return nil, err
		}
		if err := sdk.ExecCommandWithContext(ctx, true, backend, "upgrade", "--assumeyes"); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "yum", Status: sdk.StatusUpgraded}}, nil
	}
	packages, files, err := installPackages(items)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: files.Changes(item.effectivePackages(), "upgrade"),
			})
		}
		return results, nil
	}
	backend, err := p.backend()
	if err != nil {
		return nil, err
	}
	if err := files.Prepare(ctx, sdk.FetchOptionsFrom(cc)); err != nil {
		return nil, err
	}
	packages = files.Paths(packages)
	if err := sdk.ExecCommandWithContext(ctx, true, backend, append([]string{"upgrade", "--assumeyes"}, packages...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusUpgraded,
			Changes: files.Changes(item.effectivePackages(), "upgraded"),
		})
	}
	return results, nil
}

func (p *YumPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes repository metadata, use upgrade to update packages")
	}
	ctx = applyUnattended(ctx, settings)
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "yum", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	backend, err := p.backend()
	if err != nil {
		return nil, err
	}
	fmt.Println("Updating package repositories...")
	if err := sdk.ExecCommandWithContext(ctx, true, backend, "makecache", "--assumeyes"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "yum", Status: sdk.StatusUpgraded}}, nil
}

func (p *YumPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		terms = append(terms, strings.Fields(settings.Query)...)
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			terms = append(terms, strings.Fields(item.Query)...)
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
	backend, err := p.backend()
	if err != nil {
		return nil, err
	}
	searchTerm := strings.Join(terms, " ")
	fmt.Printf("Searching for: %s\n", searchTerm)
	if err := sdk.ExecCommandWithContext(ctx, false, backend, append([]string{"search"}, terms...)...); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

// handleList lists installed packages. YUM 3 only accepts "list installed",
// while DNF5 only accepts "list --installed" (DNF4 takes both), so the
// backend's version decides the syntax.
func (p *YumPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []YumItem, _ YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	backend, err := p.backend()
	if err != nil {
		return nil, err
	}
	output, err := sdk.ExecCommandOutputWithContext(ctx, backend, "--version")
	if err != nil {
		return nil, queryFailure(fmt.Sprintf("detect %s version", backend), err)
	}
	selector := "--installed"
	if strings.HasPrefix(strings.TrimSpace(output), "3.") {
		selector = "installed"
	}
	if err := sdk.ExecCommandWithContext(ctx, false, backend, "list", selector); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "yum", Status: sdk.StatusInstalled}}, nil
}

func (p *YumPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []YumItem, settings YumSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-yum",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, files, err := installPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install YUM package %s", pkg),
			})
		}
		files.Describe(&desc)
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove YUM package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "yum",
				Scope:  sdk.ScopeSystem,
				Detail: "Upgrade installed YUM packages",
			})
			return desc, nil
		}
		pkgs, files, err := installPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Upgrade YUM package %s", pkg),
			})
		}
		files.Describe(&desc)
		return desc, nil
	case "update":
		if len(items) > 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it refreshes repository metadata, use upgrade to update packages")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "yum",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh YUM repository metadata",
		})
		return desc, nil
	case "add-repository":
		value, err := extractRepoURL(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		if err := validateRepoURL(value); err != nil {
			return sdk.Description{}, err
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: value,
			Scope:  sdk.ScopeSystem,
			Detail: fmt.Sprintf("Add YUM repository %s", value),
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
	sdk.Serve(NewYumPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
