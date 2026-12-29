package main

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// SnapItem is the per-item payload accepted by the Snap plugin.
type SnapItem struct {
	sdk.PackagesItem
	Classic   bool   `json:"classic,omitempty"`
	Devmode   bool   `json:"devmode,omitempty"`
	Jailmode  bool   `json:"jailmode,omitempty"`
	Edge      bool   `json:"edge,omitempty"`
	Beta      bool   `json:"beta,omitempty"`
	Candidate bool   `json:"candidate,omitempty"`
	Stable    bool   `json:"stable,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Query     string `json:"query,omitempty"`
}

func (i SnapItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i SnapItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// SnapSettings holds provider-wide settings for Snap commands.
type SnapSettings struct {
	Classic   bool   `json:"classic,omitempty"`
	Devmode   bool   `json:"devmode,omitempty"`
	Jailmode  bool   `json:"jailmode,omitempty"`
	Edge      bool   `json:"edge,omitempty"`
	Beta      bool   `json:"beta,omitempty"`
	Candidate bool   `json:"candidate,omitempty"`
	Stable    bool   `json:"stable,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Query     string `json:"query,omitempty"`
}

// SnapPlugin implements the Snap package manager over plugin protocol v2.
type SnapPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[SnapItem, SnapSettings]
}

// NewSnapPlugin creates a new Snap plugin wired for protocol v2.
func NewSnapPlugin() *SnapPlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-snap",
		Version:     version,
		Description: "Snap universal package manager",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"snap", "universal", "linux"},
		Provides:    []string{"snap"},
		Roles:       []string{"desktop-apps"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Privilege:   system,
				Description: "Ensure packages are installed using Snap",
				Usage:       "Install any requested snaps not already present on the system",
			},
			{
				Name:        sdk.CommandInstall,
				Privilege:   system,
				Description: "Install packages using Snap",
				Usage:       "Install one or more packages with dependency resolution",
				Flags: map[string]string{
					"classic":   "Put snap in classic mode and disable security confinement",
					"devmode":   "Put snap in development mode and disable security confinement",
					"jailmode":  "Put snap in enforced confinement mode",
					"channel":   "Install from the given channel",
					"revision":  "Install the given revision of a snap",
					"edge":      "Install from the edge channel",
					"beta":      "Install from the beta channel",
					"candidate": "Install from the candidate channel",
					"stable":    "Install from the stable channel",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Privilege:   system,
				Description: "Uninstall packages using Snap",
				Usage:       "Remove one or more packages from the system",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Privilege:   user,
				Description: "Check whether requested packages are installed",
				Usage:       "Report per-item installed or not_installed status",
			},
			{
				Name:        sdk.CommandUpgrade,
				Privilege:   system,
				Description: "Upgrade installed packages",
				Usage:       "Refresh all installed snaps or specific snaps",
			},
			{
				Name:        "update",
				Privilege:   system,
				Description: "Update installed snaps",
				Usage:       "Refresh all installed snaps or specific snaps to latest versions. snap refresh itself never prompts, but when not run as root it runs through sudo, which may ask for a password unless passwordless sudo is configured; extra snap options such as channel are forwarded and snap's own exit status is preserved",
			},
			{
				Name:        "search",
				Privilege:   user,
				Description: "Search for packages",
				Usage:       "Search for packages by name or description",
			},
			{
				Name:        sdk.CommandList,
				Privilege:   user,
				Description: "List packages",
				Usage:       "List installed packages",
			},
		},
	}

	plugin := &SnapPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "snap"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *SnapPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[SnapItem, SnapSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandlePackageQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", repositoryStatus)

	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *SnapPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *SnapPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

type resolvedSnapItem struct {
	id       string
	flags    []string
	flagKey  string
	packages []string
}

type snapFlagGroup struct {
	flags    []string
	packages []string
}

func resolveSnapFlags(item SnapItem, settings SnapSettings) ([]string, error) {
	classic := settings.Classic || item.Classic
	devmode := settings.Devmode || item.Devmode
	jailmode := settings.Jailmode || item.Jailmode
	edge := settings.Edge || item.Edge
	beta := settings.Beta || item.Beta
	candidate := settings.Candidate || item.Candidate
	stable := settings.Stable || item.Stable
	channel := settings.Channel
	if item.Channel != "" {
		channel = item.Channel
	}
	revision := settings.Revision
	if item.Revision != "" {
		revision = item.Revision
	}

	for key, val := range item.Options {
		switch key {
		case "classic", "devmode", "jailmode", "edge", "beta", "candidate", "stable":
			b, ok := val.(bool)
			if !ok {
				return nil, fmt.Errorf("snap option %q requires a boolean value", key)
			}
			if !b {
				continue
			}
			switch key {
			case "classic":
				classic = true
			case "devmode":
				devmode = true
			case "jailmode":
				jailmode = true
			case "edge":
				edge = true
			case "beta":
				beta = true
			case "candidate":
				candidate = true
			case "stable":
				stable = true
			}
		case "channel", "revision":
			s, ok := val.(string)
			if !ok || strings.TrimSpace(s) == "" || strings.ContainsAny(s, "\x00\n\r") {
				return nil, fmt.Errorf("snap option %q requires a non-empty string value", key)
			}
			if key == "channel" {
				channel = s
			} else {
				revision = s
			}
		default:
			return nil, fmt.Errorf("unsupported snap option %q", key)
		}
	}

	var flags []string
	if classic {
		flags = append(flags, "--classic")
	}
	if devmode {
		flags = append(flags, "--devmode")
	}
	if jailmode {
		flags = append(flags, "--jailmode")
	}
	if edge {
		flags = append(flags, "--edge")
	}
	if beta {
		flags = append(flags, "--beta")
	}
	if candidate {
		flags = append(flags, "--candidate")
	}
	if stable {
		flags = append(flags, "--stable")
	}
	if channel != "" {
		if strings.ContainsAny(channel, "\x00\n\r") {
			return nil, fmt.Errorf("snap option %q requires a single-line value", "channel")
		}
		flags = append(flags, "--channel="+channel)
	}
	if revision != "" {
		if strings.ContainsAny(revision, "\x00\n\r") {
			return nil, fmt.Errorf("snap option %q requires a single-line value", "revision")
		}
		flags = append(flags, "--revision="+revision)
	}
	return flags, nil
}

func validateSnapPackageName(pkg string) error {
	if strings.TrimSpace(pkg) == "" || strings.HasPrefix(pkg, "-") {
		return fmt.Errorf("invalid package name: %q", pkg)
	}
	return nil
}

func resolveSnapItems(items []SnapItem, settings SnapSettings) ([]resolvedSnapItem, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	resolved := make([]resolvedSnapItem, 0, len(items))
	for _, item := range items {
		flags, err := resolveSnapFlags(item, settings)
		if err != nil {
			return nil, err
		}
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := validateSnapPackageName(pkg); err != nil {
				return nil, err
			}
		}
		resolved = append(resolved, resolvedSnapItem{
			id:       item.itemID(),
			flags:    flags,
			flagKey:  strings.Join(flags, "\x00"),
			packages: pkgs,
		})
	}
	return resolved, nil
}

func groupSnapByFlags(items []resolvedSnapItem) []snapFlagGroup {
	index := make(map[string]int)
	seen := make(map[string]map[string]bool)
	var groups []snapFlagGroup
	for _, item := range items {
		idx, ok := index[item.flagKey]
		if !ok {
			idx = len(groups)
			index[item.flagKey] = idx
			seen[item.flagKey] = make(map[string]bool)
			groups = append(groups, snapFlagGroup{flags: item.flags})
		}
		for _, pkg := range item.packages {
			if !seen[item.flagKey][pkg] {
				seen[item.flagKey][pkg] = true
				groups[idx].packages = append(groups[idx].packages, pkg)
			}
		}
	}
	return groups
}

func (p *SnapPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveSnapItems(items, settings)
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

	for _, group := range groupSnapByFlags(resolved) {
		cmdArgs := append([]string{"install"}, group.flags...)
		cmdArgs = append(cmdArgs, group.packages...)
		cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(group.packages, ", ")), 50)
		fmt.Printf("Installing packages: %s\n", strings.Join(group.packages, ", "))
		if err := p.run(ctx, sdk.CommandInstall, cmdArgs...); err != nil {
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

func (p *SnapPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveSnapItems(items, settings)
	if err != nil {
		return nil, err
	}
	installedMap, err := p.listInstalledSnaps(ctx)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, len(resolved))
	var missingItems []SnapItem
	var missingIdx []int

	for i, item := range resolved {
		allPresent := true
		for _, pkg := range item.packages {
			if installedMap[pkg] == "" {
				allPresent = false
				break
			}
		}
		if allPresent {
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

func (p *SnapPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := resolveSnapItems(items, settings)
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

	seen := make(map[string]bool)
	var packages []string
	for _, item := range resolved {
		for _, pkg := range item.packages {
			if !seen[pkg] {
				seen[pkg] = true
				packages = append(packages, pkg)
			}
		}
	}

	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packages, ", ")), 50)
	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))
	cmdArgs := append([]string{"remove"}, packages...)
	if err := p.run(ctx, sdk.CommandUninstall, cmdArgs...); err != nil {
		return nil, err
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

func (p *SnapPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	return p.runRefresh(ctx, cc, sdk.CommandUpgrade, items, settings)
}

// handleUpdate runs `snap refresh`. snap refresh itself never prompts, so no
// extra confirmation flag is added; when not running as root it is invoked
// through sudo; unattended execution uses sudo -n and fails if authorization is
// unavailable.
func (p *SnapPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	return p.runRefresh(ctx, cc, "update", items, settings)
}

func (p *SnapPlugin) runRefresh(ctx context.Context, cc *sdk.CommandContext, opName string, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		flags, err := resolveSnapFlags(SnapItem{}, settings)
		if err != nil {
			return nil, err
		}
		if cc.Options.DryRun {
			return []sdk.Result{{Item: "snap", Status: sdk.StatusPlanned}}, nil
		}
		fmt.Println("Refreshing installed snaps...")
		cmdArgs := append([]string{"refresh"}, flags...)
		if err := p.run(ctx, opName, cmdArgs...); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "snap", Status: sdk.StatusUpgraded}}, nil
	}

	resolved, err := resolveSnapItems(items, settings)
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

	for _, group := range groupSnapByFlags(resolved) {
		fmt.Printf("Refreshing packages: %s\n", strings.Join(group.packages, ", "))
		cmdArgs := append([]string{"refresh"}, group.flags...)
		cmdArgs = append(cmdArgs, group.packages...)
		if err := p.run(ctx, opName, cmdArgs...); err != nil {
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

func (p *SnapPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []SnapItem, settings SnapSettings) ([]sdk.Result, error) {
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
	fmt.Printf("Searching for: %s\n", searchTerm)

	// `snap find` is the documented command; `snap search` is only its alias
	// (snap help find / snapcraft.io docs "snap find").
	if err := p.run(ctx, "search", "find", searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *SnapPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []SnapItem, _ SnapSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, sdk.CommandList, "list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "snap", Status: sdk.StatusInstalled}}, nil
}

func (p *SnapPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []SnapItem, settings SnapSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-snap",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		resolved, err := resolveSnapItems(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, pkg := range item.packages {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Install Snap package %s", pkg),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		resolved, err := resolveSnapItems(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, pkg := range item.packages {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Remove Snap package %s", pkg),
				})
			}
		}
		return desc, nil
	case sdk.CommandUpgrade, "update":
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "snap",
				Scope:  sdk.ScopeSystem,
				Detail: "Refresh installed Snap packages",
			})
			return desc, nil
		}
		resolved, err := resolveSnapItems(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, pkg := range item.packages {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Refresh Snap package %s", pkg),
				})
			}
		}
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
	sdk.Serve(NewSnapPlugin())
}

func (p *SnapPlugin) run(ctx context.Context, operation string, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), sdk.Request{Command: operation})
	return sdk.ExecOperationWithContext(ctx, *privilege, "snap", args...)
}

//go:embed metadata.yaml
var metadataYAML []byte
