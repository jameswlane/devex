package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

//go:embed metadata.yaml
var metadataYAML []byte

const pluginName = "package-manager-macports"

// provider is also the item of the results that are about MacPorts as a whole.
const provider = "macports"

var (
	systemScope = &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	userScope   = &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
)

// MacPortsItem is the per-item payload accepted by the MacPorts plugin.
type MacPortsItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty" devex:"description=Search query string"`
}

func (i MacPortsItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i MacPortsItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// MacPortsSettings holds provider-wide settings. MacPorts has its own in
// /opt/local/etc/macports, so the plugin adds none.
type MacPortsSettings struct {
	sdk.SettingsBase
}

// MacPortsPlugin implements the MacPorts package manager over plugin protocol v2.
type MacPortsPlugin struct {
	*sdk.Provider[MacPortsItem, MacPortsSettings]
}

// NewMacPortsPlugin creates a new MacPorts plugin wired for protocol v2.
func NewMacPortsPlugin() *MacPortsPlugin {
	p := &MacPortsPlugin{Provider: sdk.NewProvider[MacPortsItem, MacPortsSettings](sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         pluginName,
		Version:      version,
		Description:  "MacPorts package manager for macOS",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"macports", "port", "macos"},
		Provides:     []string{provider},
		Roles:        []string{"system-packages"},
		Requires:     []string{},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityBatchInstall},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Privilege:   systemScope,
				Description: "Ensure ports are installed using MacPorts",
				Usage:       "Install any requested ports that are not active with the requested variants",
			},
			{
				Name:        sdk.CommandInstall,
				Privilege:   systemScope,
				Description: "Install ports using MacPorts",
				Usage:       "Install one or more ports; attach variants to the name, such as vim+python312",
			},
			{
				Name:        sdk.CommandUninstall,
				Privilege:   systemScope,
				Description: "Uninstall ports using MacPorts",
				Usage:       "Remove one or more ports that are active with the requested variants",
			},
			{
				Name:        sdk.CommandIsInstalled,
				Privilege:   userScope,
				Description: "Check whether requested ports are installed",
				Usage:       "Report per item whether its ports are active with the requested variants",
			},
			{
				Name:        "update",
				Privilege:   systemScope,
				Description: "Update the ports tree",
				Usage:       "Fetch the newest port definitions and MacPorts itself, without changing installed ports",
			},
			{
				Name:        sdk.CommandUpgrade,
				Privilege:   systemScope,
				Description: "Upgrade installed ports",
				Usage:       "Upgrade all outdated ports when no items are supplied, or only the named ones",
			},
			{
				Name:        "search",
				Privilege:   userScope,
				Description: "Search for ports",
				Usage:       "Search for ports by name or description",
			},
			{
				Name:        sdk.CommandList,
				Privilege:   userScope,
				Description: "List installed ports",
				Usage:       "List every installed port with its version and variants",
			},
		},
	})}
	p.Handle(sdk.CommandEnsureInstalled, p.handleInstall)
	p.Handle(sdk.CommandInstall, p.handleInstall)
	p.Handle(sdk.CommandUninstall, p.handleUninstall)
	p.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	p.Handle("update", p.handleUpdate)
	p.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	p.Handle("search", p.handleSearch)
	p.Handle(sdk.CommandList, p.handleList)
	p.HandleDescribe(p.handleDescribe)
	return p
}

// errOffline refuses a command that downloads: port has no option to stay offline.
func errOffline(command string) error {
	return fmt.Errorf("%s needs the network; run it without --offline", command)
}

// resolvedItem is a request item with its ports parsed.
type resolvedItem struct {
	id    string
	specs []portSpec
}

// installed reports whether every port of the item is.
func (i resolvedItem) installed(ports []installedPort) bool {
	return !slices.ContainsFunc(i.specs, func(spec portSpec) bool {
		_, ok := activePort(ports, spec)
		return !ok
	})
}

// changes describes one action on every port of the item.
func (i resolvedItem) changes(action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(i.specs))
	for _, spec := range i.specs {
		changes = append(changes, sdk.Change{Kind: "package", Action: action, Name: spec.String()})
	}
	return changes
}

// skippedChange reports a port that a command left out.
func skippedChange(spec portSpec) sdk.Change {
	return sdk.Change{Kind: "package", Action: "skipped", Name: spec.String(), Detail: map[string]any{"reason": "not installed"}}
}

func resolveItems(items []MacPortsItem) ([]resolvedItem, error) {
	resolved := make([]resolvedItem, 0, len(items))
	for _, item := range items {
		for key := range item.Options {
			return nil, fmt.Errorf("unsupported MacPorts option %q: attach variants to the port name instead, such as vim+python312", key)
		}
		packages := item.effectivePackages()
		if len(packages) == 0 {
			return nil, fmt.Errorf("no ports specified")
		}
		next := resolvedItem{id: item.itemID()}
		for _, pkg := range packages {
			spec, err := parsePortSpec(pkg)
			if err != nil {
				return nil, err
			}
			next.specs = append(next.specs, spec)
		}
		resolved = append(resolved, next)
	}
	if len(resolved) == 0 {
		return nil, fmt.Errorf("no ports specified")
	}
	return resolved, nil
}

// itemSpecs returns every port of items.
func itemSpecs(items []resolvedItem) []portSpec {
	var specs []portSpec
	for _, item := range items {
		specs = append(specs, item.specs...)
	}
	return specs
}

func plannedResults(items []resolvedItem, action string) []sdk.Result {
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusPlanned, Changes: item.changes(action)})
	}
	return results
}

// runPort runs a port command that changes the system, as root. The -N makes
// port take its default answer instead of waiting for one: a macOS
// administrator prompt connects no terminal to the plugin.
func runPort(ctx context.Context, port string, args ...string) error {
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *systemScope,
		Name:      port,
		Args:      append([]string{"-N"}, args...),
	}, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// handleInstall serves install and ensure-installed: a port that is active with
// the requested variants stays as it is, because port install NAME could replace
// it with a build that has only the default variants.
func (p *MacPortsPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	resolved, err := resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return plannedResults(resolved, "install"), nil
	}
	port, err := findPort()
	if err != nil {
		return nil, err
	}
	specs := mergeSpecs(itemSpecs(resolved))
	before, err := queryPorts(ctx, port, specs)
	if err != nil {
		return nil, err
	}
	missing := slices.DeleteFunc(specs, func(spec portSpec) bool {
		_, ok := activePort(before, spec)
		return ok
	})
	if len(missing) > 0 {
		if cc.Options.Offline {
			return nil, errOffline("install")
		}
		if err := installPorts(ctx, cc, port, missing); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		if item.installed(before) {
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusInstalled, Changes: item.changes("installed")})
	}
	return results, nil
}

// installPorts installs specs and checks that each one is active, because port
// can exit 0 without that, such as when another port replaced the requested one.
func installPorts(ctx context.Context, cc *sdk.CommandContext, port string, specs []portSpec) error {
	if err := checkVariants(ctx, port, specs); err != nil {
		return err
	}
	args := []string{"install"}
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		args = append(args, spec.args()...)
		names = append(names, spec.String())
	}
	cc.Progress("", "Installing ports: "+strings.Join(names, ", "), 50)
	shown := warnAboutHomebrew()
	if err := runPort(ctx, port, args...); err != nil {
		return err
	}
	after, err := queryPorts(ctx, port, specs)
	if err != nil {
		return err
	}
	for _, spec := range specs {
		if _, ok := activePort(after, spec); !ok {
			return fmt.Errorf("MacPorts finished, but %s is not active: run port info %s to see whether another port replaced it", spec, spec.name)
		}
	}
	shown()
	return nil
}

// handleUninstall removes every build that has the requested variants. Builds
// with other variants stay, as they are another package to DevEx.
func (p *MacPortsPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	resolved, err := resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return plannedResults(resolved, "remove"), nil
	}
	port, err := findPort()
	if err != nil {
		return nil, err
	}
	specs := itemSpecs(resolved)
	before, err := queryPorts(ctx, port, specs)
	if err != nil {
		return nil, err
	}

	var builds []installedPort
	for _, spec := range specs {
		if _, ok := activePort(before, spec); !ok {
			fmt.Printf("Port %s is not installed, skipping\n", spec)
			continue
		}
		for _, build := range before {
			if spec.matches(build) && !slices.ContainsFunc(builds, build.equal) {
				builds = append(builds, build)
			}
		}
	}
	if len(builds) > 0 {
		if err := uninstallPorts(ctx, cc, port, specs, builds); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		result := sdk.Result{Item: item.id, Status: sdk.StatusNotInstalled}
		for _, spec := range item.specs {
			if _, ok := activePort(before, spec); !ok {
				result.Changes = append(result.Changes, skippedChange(spec))
				continue
			}
			result.Status = sdk.StatusRemoved
			result.Changes = append(result.Changes, sdk.Change{Kind: "package", Action: "removed", Name: spec.String()})
		}
		results = append(results, result)
	}
	return results, nil
}

// uninstallPorts removes builds and checks that they are gone.
func uninstallPorts(ctx context.Context, cc *sdk.CommandContext, port string, specs []portSpec, builds []installedPort) error {
	args := []string{"uninstall"}
	names := make([]string, 0, len(builds))
	for _, build := range builds {
		args = append(args, build.args()...)
		names = append(names, strings.Join(build.args(), " "))
	}
	cc.Progress("", "Removing ports: "+strings.Join(names, ", "), 50)
	if err := runPort(ctx, port, args...); err != nil {
		return err
	}
	after, err := queryPorts(ctx, port, specs)
	if err != nil {
		return err
	}
	for i, build := range builds {
		if slices.ContainsFunc(after, build.equal) {
			return fmt.Errorf("MacPorts finished, but %s is still installed", names[i])
		}
	}
	return nil
}

func (p *MacPortsPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	resolved, err := resolveItems(items)
	if err != nil {
		return nil, err
	}
	port, err := findPort()
	if err != nil {
		return nil, err
	}
	ports, err := queryPorts(ctx, port, itemSpecs(resolved))
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		status := sdk.StatusNotInstalled
		if item.installed(ports) {
			status = sdk.StatusInstalled
		}
		results = append(results, sdk.Result{Item: item.id, Status: status})
	}
	return results, nil
}

// handleUpdate refreshes the ports tree. Installed ports change only in
// handleUpgrade, which in turn never refreshes the tree.
func (p *MacPortsPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("update takes no arguments; use upgrade to upgrade ports")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: provider, Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, errOffline("update")
	}
	port, err := findPort()
	if err != nil {
		return nil, err
	}
	fmt.Println("Updating MacPorts and its ports tree...")
	if err := runPort(ctx, port, "selfupdate"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: provider, Status: sdk.StatusUpgraded}}, nil
}

func (p *MacPortsPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	if len(items) == 0 {
		if cc.Options.DryRun {
			return []sdk.Result{{Item: provider, Status: sdk.StatusPlanned}}, nil
		}
		if cc.Options.Offline {
			return nil, errOffline("upgrade")
		}
		port, err := findPort()
		if err != nil {
			return nil, err
		}
		if err := runPort(ctx, port, "upgrade", "outdated"); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: provider, Status: sdk.StatusUpgraded}}, nil
	}

	resolved, err := resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return plannedResults(resolved, "upgrade"), nil
	}
	port, err := findPort()
	if err != nil {
		return nil, err
	}
	specs := itemSpecs(resolved)
	before, err := queryPorts(ctx, port, specs)
	if err != nil {
		return nil, err
	}
	// Without variants in the command, port upgrade keeps those of the build.
	args := []string{"upgrade"}
	for _, spec := range specs {
		if _, ok := activePort(before, spec); !ok {
			fmt.Printf("Port %s is not installed, skipping\n", spec)
		} else if !slices.Contains(args[1:], spec.name) {
			args = append(args, spec.name)
		}
	}
	after := before
	if len(args) > 1 {
		if cc.Options.Offline {
			return nil, errOffline("upgrade")
		}
		if err := runPort(ctx, port, args...); err != nil {
			return nil, err
		}
		if after, err = queryPorts(ctx, port, specs); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, upgradeResult(item, before, after))
	}
	return results, nil
}

// upgradeResult compares the active builds of an item, because port upgrade
// exits 0 whether or not there was a newer version. An item with a port that is
// missing is upgraded when another of its ports was, and else not installed.
func upgradeResult(item resolvedItem, before, after []installedPort) sdk.Result {
	result := sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled}
	if !item.installed(before) {
		result.Status = sdk.StatusNotInstalled
	}
	for _, spec := range item.specs {
		from, ok := activePort(before, spec)
		if !ok {
			result.Changes = append(result.Changes, skippedChange(spec))
			continue
		}
		to, ok := activePort(after, spec)
		if !ok {
			return sdk.Result{Item: item.id, Status: sdk.StatusFailed, Error: fmt.Sprintf("%s is no longer installed after the upgrade", spec)}
		}
		if !from.equal(to) {
			result.Status = sdk.StatusUpgraded
			result.Changes = append(result.Changes, sdk.Change{
				Kind:   "package",
				Action: "upgraded",
				Name:   spec.String(),
				Detail: map[string]any{"from": from.version, "to": to.version},
			})
		}
	}
	return result
}

func (p *MacPortsPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	var terms []string
	for _, item := range items {
		if item.Query != "" {
			terms = append(terms, item.Query)
			continue
		}
		terms = append(terms, item.effectivePackages()...)
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}
	for _, term := range terms {
		if strings.TrimSpace(term) == "" || strings.HasPrefix(term, "-") {
			return nil, fmt.Errorf("invalid search term %q", term)
		}
	}
	if err := printQuery(ctx, append([]string{"search"}, terms...)...); err != nil {
		return nil, err
	}
	return cc.ItemResults(strings.Join(terms, " "), sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *MacPortsPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []MacPortsItem, _ MacPortsSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed to check specific ports")
	}
	if err := printQuery(ctx, "installed"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: provider, Status: sdk.StatusInstalled}}, nil
}

// printQuery runs a read-only port command and prints its answer.
func printQuery(ctx context.Context, args ...string) error {
	port, err := findPort()
	if err != nil {
		return err
	}
	stdout, stderr, err := sdk.RunQuery(ctx, port, args...)
	fmt.Print(stdout)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprint(os.Stderr, stderr)
	return nil
}

func (p *MacPortsPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []MacPortsItem, _ MacPortsSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        pluginName,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	add := func(target, detail string) {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionPackage, Target: target, Scope: sdk.ScopeSystem, Detail: detail})
	}
	verbs := map[string]string{
		sdk.CommandInstall:         "Install",
		sdk.CommandEnsureInstalled: "Install",
		sdk.CommandUninstall:       "Uninstall",
		sdk.CommandUpgrade:         "Upgrade",
	}
	verb, ok := verbs[targetCommand]
	switch {
	case !ok:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	case targetCommand == sdk.CommandUpgrade && len(items) == 0:
		add(provider, "Upgrade all outdated ports")
		return desc, nil
	}
	resolved, err := resolveItems(items)
	if err != nil {
		return sdk.Description{}, err
	}
	for _, spec := range itemSpecs(resolved) {
		add(spec.String(), fmt.Sprintf("%s port %s", verb, spec))
	}
	return desc, nil
}

func main() {
	sdk.Serve(NewMacPortsPlugin())
}
