package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

var version = "dev" // Set by goreleaser

// DnfItem is the per-item payload accepted by the DNF plugin.
type DnfItem struct {
	sdk.PackagesItem `devex:"operands=install:url|ensure-installed:url|upgrade:url|add-repository:url|enable-copr:repository|import-key:key"`

	Verification sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Additional checks for one signed RPM file or HTTPS download"`
	URL          string                   `json:"url,omitempty" devex:"source=url"`
	RepoID       string                   `json:"repo_id,omitempty" devex:"description=Repository ID to enable or expect in status checks"`
	Project      string                   `json:"project,omitempty" devex:"source=repository"`
	Key          string                   `json:"key,omitempty" devex:"source=key"`
	Query        string                   `json:"query,omitempty"`
}

func (i DnfItem) effectivePackages() []string {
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

func (i DnfItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	for _, s := range []string{i.URL, i.RepoID, i.Project, i.Key, i.Query} {
		if s != "" {
			return s
		}
	}
	return ""
}

// DnfSettings holds provider-wide settings for DNF commands.
type DnfSettings struct {
	NonInteractive bool   `json:"non_interactive,omitempty"`
	URL            string `json:"url,omitempty" devex:"source=url"`
	RepoID         string `json:"repo_id,omitempty"`
	Project        string `json:"project,omitempty" devex:"source=repository"`
	Key            string `json:"key,omitempty" devex:"source=key"`
	Query          string `json:"query,omitempty"`
}

// DnfPlugin implements the DNF package manager over plugin protocol v2.
type DnfPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[DnfItem, DnfSettings]
}

// NewDnfPlugin creates a new DNF plugin wired for protocol v2.
func NewDnfPlugin() *DnfPlugin {
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-dnf",
		Version:     version,
		Description: "DNF package manager for Fedora/RHEL",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"dnf", "fedora", "rhel", "linux"},
		Provides:    []string{"dnf"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed using DNF"},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages using DNF",
				Usage:       "Install repository packages or signed RPMs from local files or HTTPS after verification",
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages using DNF",
				Usage:       "Remove one or more packages from the system",
			},
			{Name: sdk.CommandIsInstalled, Description: "Check whether requested RPM packages are installed"},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages"},
			{
				Name:        sdk.CommandList,
				Description: "List installed packages",
				Usage:       "List installed packages in DNF's human-readable format",
			},
			{
				Name:        "update",
				Description: "Update package repositories",
				Usage:       "Update package repository information",
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
			},
			{Name: "add-repository", Description: "Add a repository from an HTTPS .repo URL"},
			{Name: "enable-repository", Description: "Enable a configured repository by ID"},
			{Name: "enable-copr", Description: "Enable a COPR owner/project"},
			{Name: "import-key", Description: "Import a GPG key from HTTPS or an absolute file path"},
		},
	}

	plugin := &DnfPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "dnf"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *DnfPlugin) initProvider(info sdk.PluginInfo) {
	info.Commands = append(info.Commands, sdk.PluginCommand{Name: sdk.CommandAutoremove, Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Description: "Remove orphaned packages"})
	prov := sdk.NewProvider[DnfItem, DnfSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandAutoremove, handleAutoremove)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageItemQuery(sdk.CommandRepositoryStatus, "Check package origin against distribution and declared repositories", repositoryStatus)
	prov.HandlePackageQuery(sdk.CommandSecurityUpdates, "Check for security updates", byName(securityUpdates))
	prov.HandlePackageQuery(sdk.CommandPackageInfo, "Read installed package information", byName(rpm.PackageInfo))
	prov.HandlePackageQuery(sdk.CommandDependents, "List installed reverse dependencies", byName(getDnfDependents))

	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle("add-repository", p.handleAddRepository)
	prov.Handle("enable-repository", p.handleEnableRepository)
	prov.Handle("enable-copr", p.handleEnableCopr)
	prov.Handle("import-key", p.handleImportKey)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *DnfPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *DnfPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func (p *DnfPlugin) checkAvailable() error {
	if !p.IsAvailable() {
		return fmt.Errorf("dnf is not available on this system")
	}
	return nil
}

func applyUnattended(ctx context.Context, settings DnfSettings) context.Context {
	if settings.NonInteractive {
		return sdk.WithUnattended(ctx)
	}
	return ctx
}

func collectPackages(items []DnfItem) ([]string, error) {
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
func installPackages(items []DnfItem) ([]string, rpm.Files, error) {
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

func (p *DnfPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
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
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}

	if err := files.Prepare(ctx, sdk.FetchOptionsFrom(cc)); err != nil {
		return nil, err
	}
	packages = files.Paths(packages)
	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 50)
	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	cmdArgs := append([]string{"install", "--assumeyes"}, packages...)
	if err := sdk.ExecCommandWithContext(ctx, true, "dnf", cmdArgs...); err != nil {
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

func (p *DnfPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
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
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, len(items))
	var missingItems []DnfItem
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

// handleUninstall removes packages after confirming each specification matches
// an installed package, because DNF can succeed when nothing matches.
func (p *DnfPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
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
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}

	// DNF can exit successfully when no installed packages match. Check every
	// package specification before starting the transaction so mixed requests
	// cannot silently remove only the installed subset.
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
	if err := sdk.ExecCommandWithContext(ctx, true, "dnf", cmdArgs...); err != nil {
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

// requireInstalledMatch resolves spec the way `dnf remove` does against
// installed packages only: first by name, glob or NEVRA, then by provided
// capability. The queries read the local RPM database, so they need no
// elevation or network access.
func requireInstalledMatch(ctx context.Context, spec string) error {
	if strings.HasPrefix(spec, "-") {
		return fmt.Errorf("cannot remove package %q: package specifications must not start with '-'", spec)
	}
	if versionRelation.MatchString(spec) {
		installed, err := rpmIsInstalled(ctx, spec)
		if err != nil {
			return fmt.Errorf("cannot remove package %q: %w", spec, err)
		}
		if installed {
			return nil
		}
		return fmt.Errorf("cannot remove package %q: no installed package matches", spec)
	}
	spec = rpm.PackageOf(spec)
	for _, selector := range [][]string{{spec}, {"--whatprovides", spec}} {
		matched, err := installedQueryMatches(ctx, selector...)
		if err != nil {
			return fmt.Errorf("cannot remove package %q: installed-package query failed: %w", spec, err)
		}
		if matched {
			return nil
		}
	}
	return fmt.Errorf("cannot remove package %q: no installed package matches", spec)
}

// installedQueryMatches runs an installed-only repoquery and reports whether it
// printed any package. A failed query includes DNF's stderr in its error and
// keeps the native exit error wrapped.
func installedQueryMatches(ctx context.Context, selector ...string) (bool, error) {
	args := append([]string{"repoquery", "--installed", "--quiet", "--cacheonly"}, selector...)
	output, err := sdk.ExecCommandOutputWithContext(ctx, "dnf", args...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
				return false, fmt.Errorf("%s: %w", stderr, err)
			}
		}
		return false, err
	}
	return strings.TrimSpace(output) != "", nil
}

func (p *DnfPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	if len(items) == 0 {
		if cc.Options.DryRun {
			return []sdk.Result{{Item: "dnf", Status: sdk.StatusPlanned}}, nil
		}
		if err := p.checkAvailable(); err != nil {
			return nil, err
		}
		if err := sdk.ExecCommandWithContext(ctx, true, "dnf", "upgrade", "--assumeyes"); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "dnf", Status: sdk.StatusUpgraded}}, nil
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
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if err := files.Prepare(ctx, sdk.FetchOptionsFrom(cc)); err != nil {
		return nil, err
	}
	packages = files.Paths(packages)
	if err := sdk.ExecCommandWithContext(ctx, true, "dnf", append([]string{"upgrade", "--assumeyes"}, packages...)...); err != nil {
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

// handleUpdate refreshes repository metadata with `dnf makecache --assumeyes`.
func (p *DnfPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes repository metadata, use upgrade to update packages")
	}
	ctx = applyUnattended(ctx, settings)
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "dnf", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	fmt.Println("Updating package repositories...")
	if err := sdk.ExecCommandWithContext(ctx, true, "dnf", "makecache", "--assumeyes"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "dnf", Status: sdk.StatusUpgraded}}, nil
}

// handleSearch searches repositories with each term passed as a separate keyword.
func (p *DnfPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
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
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}

	searchTerm := strings.Join(terms, " ")
	fmt.Printf("Searching for: %s\n", searchTerm)

	if err := sdk.ExecCommandWithContext(ctx, false, "dnf", append([]string{"search"}, terms...)...); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

// handleList prints installed packages in DNF's human-readable format.
func (p *DnfPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []DnfItem, _ DnfSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if err := sdk.ExecCommandWithContext(ctx, false, "dnf", "list", "--installed"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "dnf", Status: sdk.StatusInstalled}}, nil
}

func (p *DnfPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []DnfItem, settings DnfSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-dnf",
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
				Detail: fmt.Sprintf("Install DNF package %s", pkg),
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
				Detail: fmt.Sprintf("Remove DNF package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "dnf",
				Scope:  sdk.ScopeSystem,
				Detail: "Upgrade installed DNF packages",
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
				Detail: fmt.Sprintf("Upgrade DNF package %s", pkg),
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
			Target: "dnf",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh DNF repository metadata",
		})
		return desc, nil
	case "add-repository", "enable-repository", "enable-copr", "import-key":
		value, err := extractSingleRepoArg(targetCommand, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		if err := validateRepoArg(targetCommand, value); err != nil {
			return sdk.Description{}, err
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: value,
			Scope:  sdk.ScopeSystem,
			Detail: fmt.Sprintf("Run DNF %s for %s", targetCommand, value),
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

// main dispatches plugin commands over protocol v2.
func main() {
	sdk.Serve(NewDnfPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
