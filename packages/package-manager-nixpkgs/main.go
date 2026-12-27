package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NixpkgsItem is the per-item payload accepted by the Nixpkgs plugin.
type NixpkgsItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i NixpkgsItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i NixpkgsItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// NixpkgsSettings holds provider-wide settings for Nixpkgs commands.
type NixpkgsSettings struct {
	Query string `json:"query,omitempty"`
}

// NixpkgsPlugin implements the Nixpkgs package manager over protocol v2.
type NixpkgsPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[NixpkgsItem, NixpkgsSettings]
}

// NewNixpkgsPlugin creates a new Nixpkgs plugin wired for protocol v2.
func NewNixpkgsPlugin() *NixpkgsPlugin {
	// Every operation acts on the invoking user's profile and must never elevate.
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-nixpkgs",
		Version:     version,
		Description: "Nix packages collection",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"nix", "nixpkgs", "functional"},
		Provides:    []string{"nixpkgs"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed in the user profile", Usage: "Install requested derivation names not already installed", Privilege: user},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages", Privilege: user},
			{Name: sdk.CommandIsInstalled, Description: "Check whether every package is installed", Privilege: user},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages into the user profile",
				Usage:       "Install packages by derivation name (nix-env --install)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages from the user profile",
				Usage:       "Uninstall packages by derivation name (nix-env --uninstall)",
				Privilege:   user,
			},
			{
				Name:        "update",
				Description: "Update package sources",
				Usage:       "Refresh the user's Nix channels, the package source nix-env installs from (nix-channel --update [channel...]); use the nixflake plugin for flakes",
				Privilege:   user,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "List available packages whose derivation name matches each term (nix-env --query --available)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List packages installed in the user profile (nix-env --query --installed)",
				Privilege:   user,
			},
		},
	}

	plugin := &NixpkgsPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "nix-env"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *NixpkgsPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[NixpkgsItem, NixpkgsSettings](info)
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
func (p *NixpkgsPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *NixpkgsPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectNixpkgsPackages(items []NixpkgsItem) ([]string, error) {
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

func nixpkgsChanges(packages []string, action string) []sdk.Change {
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

func (p *NixpkgsPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, settings NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectNixpkgsPackages(items); err != nil {
		return nil, err
	}
	installed, err := p.installedSet(ctx)
	if err != nil {
		return nil, err
	}
	var alreadyInstalled []sdk.Result
	var toInstall []NixpkgsItem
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

// handleInstall installs by derivation name (`nix-env --install git`), which is
// what the app definitions provide. `nix-env -iA nixpkgs.git` selects by
// attribute path and is faster, and `nix profile install nixpkgs#git` is the
// flake equivalent; that one belongs to the nixflake plugin.
func (p *NixpkgsPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, _ NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectNixpkgsPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: nixpkgsChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, "nix-env", append([]string{"--install"}, packages...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: nixpkgsChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *NixpkgsPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, _ NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectNixpkgsPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: nixpkgsChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	if err := p.run(ctx, cc.Request, "nix-env", append([]string{"--uninstall"}, packages...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: nixpkgsChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *NixpkgsPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, _ NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		packages, err := collectNixpkgsPackages(items)
		if err != nil {
			return nil, err
		}
		if cc.Options.DryRun {
			results := make([]sdk.Result, 0, len(items))
			for _, item := range items {
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusPlanned,
					Changes: nixpkgsChanges(item.effectivePackages(), "upgrade"),
				})
			}
			return results, nil
		}
		if err := p.run(ctx, cc.Request, "nix-env", append([]string{"--upgrade"}, packages...)...); err != nil {
			return nil, err
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusUpgraded,
				Changes: nixpkgsChanges(item.effectivePackages(), "upgraded"),
			})
		}
		return results, nil
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "nixpkgs", Status: sdk.StatusPlanned}}, nil
	}
	if err := p.run(ctx, cc.Request, "nix-env", "--upgrade"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "nixpkgs", Status: sdk.StatusUpgraded}}, nil
}

// handleSearch passes each term as its own selector: nix-env matches derivation
// names, which never contain spaces, so a joined phrase could never match.
func (p *NixpkgsPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, settings NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		if strings.HasPrefix(settings.Query, "-") {
			return nil, fmt.Errorf("invalid search term: %q", settings.Query)
		}
		terms = append(terms, settings.Query)
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			if strings.HasPrefix(item.Query, "-") {
				return nil, fmt.Errorf("invalid search term: %q", item.Query)
			}
			terms = append(terms, item.Query)
			continue
		}
		for _, term := range item.effectivePackages() {
			if strings.TrimSpace(term) == "" || strings.HasPrefix(term, "-") {
				return nil, fmt.Errorf("invalid search term: %q", term)
			}
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}
	fmt.Printf("Searching for: %s\n", strings.Join(terms, ", "))

	if err := p.run(ctx, cc.Request, "nix-env", append([]string{"--query", "--available"}, terms...)...); err != nil {
		return nil, err
	}
	return cc.ItemResults(strings.Join(terms, " "), sdk.Result{Status: sdk.StatusInstalled}), nil
}

// handleUpdate refreshes the user's channels. nix-env installs from
// ~/.nix-defexpr/channels, and `nix-channel --update` is the documented way to
// fetch their latest expressions (Nix manual: nix-channel). It acts on the
// invoking user's channels, never elevates, and does not prompt. Flake users
// refresh inputs through the nixflake plugin instead.
func (p *NixpkgsPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, _ NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var channels []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("invalid channel name: %q", item.ID)
		}
		for _, ch := range pkgs {
			if strings.TrimSpace(ch) == "" || strings.HasPrefix(ch, "-") {
				return nil, fmt.Errorf("invalid channel name: %q", ch)
			}
			channels = append(channels, ch)
		}
	}
	if cc.Options.DryRun {
		if len(items) == 0 {
			return []sdk.Result{{Item: "nixpkgs", Status: sdk.StatusPlanned}}, nil
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned})
		}
		return results, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	if len(channels) == 0 {
		fmt.Println("Updating Nix channels...")
	} else {
		fmt.Printf("Updating Nix channels: %s\n", strings.Join(channels, ", "))
	}
	if err := p.run(ctx, cc.Request, "nix-channel", append([]string{"--update"}, channels...)...); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return []sdk.Result{{Item: "nixpkgs", Status: sdk.StatusUpgraded}}, nil
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusUpgraded})
	}
	return results, nil
}

func (p *NixpkgsPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []NixpkgsItem, _ NixpkgsSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, cc.Request, "nix-env", "--query", "--installed"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "nixpkgs", Status: sdk.StatusInstalled}}, nil
}

func (p *NixpkgsPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []NixpkgsItem, _ NixpkgsSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-nixpkgs",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectNixpkgsPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Install Nixpkgs package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectNixpkgsPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Uninstall Nixpkgs package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "nixpkgs",
				Scope:  sdk.ScopeUser,
				Detail: "Upgrade all packages in the user's Nix profile",
			})
			return desc, nil
		}
		pkgs, err := collectNixpkgsPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Upgrade Nixpkgs package %s", pkg),
			})
		}
		return desc, nil
	case "update":
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "nix-channel",
			Scope:  sdk.ScopeUser,
			Detail: "Update user's Nix channels",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes a Nix tool (nix-env or nix-channel) with the privilege
// advertised for req.
func (p *NixpkgsPlugin) run(ctx context.Context, req sdk.Request, tool string, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	native, lookupErr := exec.LookPath(tool)
	if lookupErr != nil {
		return fmt.Errorf("%s is not available on this system; install Nix", tool)
	}
	native, err := filepath.Abs(native)
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: *privilege, Name: native, Args: args, Dir: dir}, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func main() {
	sdk.Serve(NewNixpkgsPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
