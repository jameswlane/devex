package main

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

const errMissingWinget = "winget is not installed or not on PATH; install or update App Installer from the Microsoft Store (https://aka.ms/getwinget), then open a new terminal and retry"

// desktopOverride replaces the manifest switches, so Docker asks the user to
// accept its terms. An upgrade names no backend: Docker Desktop then keeps the
// one it uses, and its images, containers and volumes stay there.
func desktopOverride(command, backend string) string {
	if command == sdk.CommandUpgrade {
		return "install --quiet --no-windows-containers"
	}
	return "install --quiet --backend=" + cmp.Or(backend, defaultBackend) + " --no-windows-containers"
}

// backendDetail says in a plan which backend Docker Desktop gets.
func backendDetail(verb, id, backend string) string {
	switch {
	case !strings.EqualFold(id, desktopID):
	case verb == "install":
		return ", with the " + cmp.Or(backend, defaultBackend) + " backend; for all users, Docker's installer also turns on Hyper-V if this Windows has it"
	case verb == "upgrade":
		return ", which keeps the backend it uses"
	}
	return ""
}

// architecture is the processor of this PC.
var architecture = runtime.GOARCH

// checkBackend refuses a backend that Docker's installer would replace with WSL
// 2 without saying so.
func checkBackend(arch, backend string) error {
	if arch == "arm64" && backend != "" && backend != defaultBackend {
		return fmt.Errorf("backend: Docker Desktop has only %s on Windows for Arm, not %s", defaultBackend, backend)
	}
	return nil
}

func changeFlags(command, id, backend string) []string {
	if command == sdk.CommandUninstall {
		return []string{"--silent", "--accept-source-agreements", "--disable-interactivity"}
	}
	if strings.EqualFold(id, desktopID) {
		return []string{"--silent", "--accept-source-agreements", "--disable-interactivity", "--override", desktopOverride(command, backend)}
	}
	return packageChange
}

// Flags every query or change passes so winget never waits for a prompt.
var (
	sourceAgreement = []string{"--accept-source-agreements", "--disable-interactivity"}
	packageChange   = []string{"--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity"}
)

// WingetPlugin implements the Windows Package Manager through winget over protocol v2.
type WingetPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[WingetItem, WingetSettings]
}

// NewWingetPlugin creates a new winget plugin wired for protocol v2.
func NewWingetPlugin() *WingetPlugin {
	// Commands default to user scope; machine (alias system) overrides the launch
	// privilege to system scope before the SDK launches the plugin, and every
	// winget call also passes the requested scope to sdk.RunOperation.
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	machinePrivilege := map[string]*sdk.OperationPrivilege{
		"machine": {Scope: sdk.ScopeSystem},
		"system":  {Scope: sdk.ScopeSystem},
	}
	query, queryScopes := user, machinePrivilege
	if runtime.GOOS == "windows" {
		query = &sdk.OperationPrivilege{Scope: queryPrivilege(request{})}
		queryScopes = nil
	}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-winget",
		Version:     version,
		Description: "Windows Package Manager (winget)",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"winget", "windows", "package-manager"},
		Provides:    []string{"winget"},
		Roles:       []string{"system-packages", "desktop-apps"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:            sdk.CommandEnsureInstalled,
				Description:     "Ensure packages are installed by winget package identifier",
				Usage:           "Install any requested packages not already installed; scope=machine needs an elevated terminal",
				Flags:           map[string]string{"scope": "user or machine (alias system)"},
				Privilege:       user,
				ScopePrivileges: machinePrivilege,
			},
			{
				Name:            sdk.CommandInstall,
				Description:     "Install packages by winget package identifier",
				Usage:           "Install packages (winget install --id <id> --exact --source <source> --no-upgrade ...); scope=machine needs an elevated terminal",
				Flags:           map[string]string{"scope": "user or machine (alias system)"},
				Privilege:       user,
				ScopePrivileges: machinePrivilege,
			},
			{
				Name:            sdk.CommandIsInstalled,
				Description:     "Check whether every package is installed",
				Usage:           "Check installed packages by identifier (winget list --id <id> --exact) at the requested scope",
				Flags:           map[string]string{"scope": "user or machine (alias system)"},
				Privilege:       query,
				ScopePrivileges: queryScopes,
			},
			{
				Name:            sdk.CommandUninstall,
				Description:     "Uninstall packages by winget package identifier",
				Usage:           "Uninstall packages (winget uninstall --id <id> --exact ...); scope=machine needs an elevated terminal",
				Flags:           map[string]string{"scope": "user or machine (alias system)"},
				Privilege:       user,
				ScopePrivileges: machinePrivilege,
			},
			{
				Name:        "update",
				Description: "Refresh winget source metadata",
				Usage:       "Refresh source indexes without changing packages (winget source update)",
				Privilege:   user,
			},
			{
				Name:            sdk.CommandUpgrade,
				Description:     "Upgrade selected packages",
				Usage:           "Upgrade only the given packages (winget upgrade --id <id> --exact --source <source> ...); scope=machine needs an elevated terminal",
				Flags:           map[string]string{"scope": "user or machine (alias system)"},
				Privilege:       user,
				ScopePrivileges: machinePrivilege,
			},
			{
				Name:        "search",
				Description: "Search winget sources",
				Usage:       "Search configured sources (winget search --query <term>)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed packages",
				Usage:       "List installed packages (winget list)",
				Privilege:   user,
			},
		},
	}

	plugin := &WingetPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "winget"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *WingetPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[WingetItem, WingetSettings](info)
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
func (p *WingetPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *WingetPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

// nativeVerb maps a plugin command to the winget command it runs.
var nativeVerb = map[string]string{
	sdk.CommandInstall:         "install",
	sdk.CommandEnsureInstalled: "install",
	sdk.CommandUninstall:       "uninstall",
	sdk.CommandUpgrade:         "upgrade",
}

func wingetChanges(ids []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(ids))
	for _, id := range ids {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   id,
		})
	}
	return changes
}

func (p *WingetPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req, err := parseRequest(cc, items, settings)
	if err != nil {
		return studioRefusals(items, err), err
	}
	if !p.IsAvailable() && !hasStudio(items) {
		return nil, fmt.Errorf("%s", errMissingWinget)
	}

	var alreadyInstalled []sdk.Result
	var toInstall []WingetItem
	for _, item := range items {
		if item.VisualStudio != nil {
			toInstall = append(toInstall, item)
			continue
		}
		allPresent := true
		for _, id := range item.effectivePackages() {
			present, err := p.isPackageInstalled(ctx, req, id)
			if err != nil {
				return nil, err
			}
			if !present {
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
	// The item that supplied the batch scope may already be installed.
	resolved := *cc
	resolved.Options.Scope = req.scope
	installedResults, err := p.handleChange(ctx, &resolved, sdk.CommandInstall, toInstall, settings)
	return append(alreadyInstalled, installedResults...), err
}

func (p *WingetPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	return p.handleChange(ctx, cc, sdk.CommandInstall, items, settings)
}

func (p *WingetPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	return p.handleChange(ctx, cc, sdk.CommandUninstall, items, settings)
}

func (p *WingetPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	return p.handleChange(ctx, cc, sdk.CommandUpgrade, items, settings)
}

// handleChange installs, removes or upgrades each package with its own winget
// call, so a failure names the package and keeps winget's exit status.
func (p *WingetPlugin) handleChange(ctx context.Context, cc *sdk.CommandContext, command string, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req, err := parseRequest(cc, items, settings)
	if err != nil {
		return studioRefusals(items, err), err
	}
	if command == sdk.CommandInstall {
		if err := checkBackend(architecture, req.backend); err != nil {
			return nil, err
		}
	}
	verb := nativeVerb[command]
	plans, failed, err := planStudioChanges(ctx, items, command, req.offline)
	if err != nil {
		return []sdk.Result{studioFailure(failed, err)}, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for index, item := range items {
			if plan, ok := plans[index]; ok {
				results = append(results, plan.preview(item))
				continue
			}
			changes := wingetChanges(item.effectivePackages(), verb)
			for n, change := range changes {
				if verb == "install" && strings.EqualFold(change.Name, desktopID) {
					changes[n].Detail = map[string]any{"backend": cmp.Or(req.backend, defaultBackend)}
				}
			}
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned, Changes: changes})
		}
		return results, nil
	}
	if !p.IsAvailable() && (command == sdk.CommandUpgrade || !hasStudio(items)) {
		return nil, fmt.Errorf("%s", errMissingWinget)
	}
	if sdk.IsUnattended(ctx) && req.scope == "" {
		return nil, sdk.NewAuthorizationRequiredError(
			fmt.Sprintf("unattended winget %s requires an explicit --scope so winget never raises a UAC prompt; pass --scope=user for user-scope installers or run from an elevated terminal with --scope=machine", command),
			nil,
		)
	}

	removesDesktop := command == sdk.CommandUninstall && slices.ContainsFunc(req.ids, func(id string) bool { return strings.EqualFold(id, desktopID) })
	if removesDesktop && sdk.IsUnattended(ctx) {
		return nil, fmt.Errorf("nothing was removed: Docker Desktop's uninstaller waits until somebody closes its window; run this command in a terminal on this PC, or remove it in Settings > Apps > Installed apps")
	}

	doneStatus := sdk.StatusInstalled
	doneAction := "installed"
	switch command {
	case sdk.CommandUninstall:
		doneStatus = sdk.StatusRemoved
		doneAction = "removed"
	case sdk.CommandUpgrade:
		doneStatus = sdk.StatusUpgraded
		doneAction = "upgraded"
	}

	results := make([]sdk.Result, 0, len(items))
	for index, item := range items {
		if item.VisualStudio != nil && command != sdk.CommandUpgrade {
			if index > 0 {
				if plans[index], err = item.replanStudio(ctx, command, plans[index]); err != nil {
					return append(results, studioFailure(item, err)), err
				}
			}
			result, err := p.changeStudio(ctx, item, command, plans[index])
			if err != nil {
				return append(results, studioFailure(item, err)), err
			}
			results = append(results, result)
			continue
		}
		allAlreadyDone := true
		source, _ := item.Options["source"].(string)
		for _, id := range item.effectivePackages() {
			argv := req.changeArgs(command, id, source)

			fmt.Printf("Running winget %s: %s\n", verb, id)
			if removesDesktop && strings.EqualFold(id, desktopID) {
				fmt.Fprintln(os.Stderr, "Docker's uninstaller opens a window, also in a quiet run. Close it when it says that it's done.")
			}
			err := p.run(ctx, req.privilege(), argv...)
			if wingetRestart(err) {
				restartNotice(id)
				err = nil
			}
			if err == nil {
				allAlreadyDone = false
				continue
			}
			if ctx.Err() != nil {
				return results, err
			}
			if code, ok := hresult(err); ok && isAlreadyDone(command, code) {
				fmt.Printf("%s: %s\n", id, alreadyDoneMessage(command))
				continue
			}
			return results, explain(command, id, req.scope, err)
		}
		if allAlreadyDone {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusAlreadyInstalled,
			})
		} else {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  doneStatus,
				Changes: wingetChanges(item.effectivePackages(), doneAction),
			})
		}
	}
	return results, nil
}

func (p *WingetPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, _ WingetSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes winget sources, use upgrade <id>... to upgrade packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "winget", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	if err := p.run(ctx, sdk.ScopeUser, "source", "update", "--disable-interactivity"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "winget", Status: sdk.StatusUpgraded}}, nil
}

func (p *WingetPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		if strings.HasPrefix(settings.Query, "-") || strings.ContainsAny(settings.Query, "\x00\r\n") {
			return nil, fmt.Errorf("invalid search term: %q", settings.Query)
		}
		terms = append(terms, settings.Query)
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			if strings.HasPrefix(item.Query, "-") || strings.ContainsAny(item.Query, "\x00\r\n") {
				return nil, fmt.Errorf("invalid search term: %q", item.Query)
			}
			terms = append(terms, item.Query)
			continue
		}
		for _, term := range item.effectivePackages() {
			if strings.TrimSpace(term) == "" || strings.HasPrefix(term, "-") || strings.ContainsAny(term, "\x00\r\n") {
				return nil, fmt.Errorf("invalid search term: %q", term)
			}
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}
	query := strings.Join(terms, " ")
	argv := append([]string{"search", "--query", query}, sourceAgreement...)
	err := p.run(ctx, sdk.ScopeUser, argv...)
	if code, ok := hresult(err); ok && code == hrNoApplicationsFound && ctx.Err() == nil {
		return nil, fmt.Errorf("no winget package matches %q: %w", query, err)
	}
	if err != nil {
		return nil, err
	}
	return cc.ItemResults(query, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *WingetPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []WingetItem, _ WingetSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed <id> to check specific packages")
	}
	if err := p.run(ctx, sdk.ScopeUser, append([]string{"list"}, sourceAgreement...)...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "winget", Status: sdk.StatusInstalled}}, nil
}

func (p *WingetPlugin) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []WingetItem, settings WingetSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-winget",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUninstall, sdk.CommandUpgrade:
		req, err := parseRequest(cc, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		verb := nativeVerb[targetCommand]
		if verb == "install" {
			if err := checkBackend(architecture, req.backend); err != nil {
				return sdk.Description{}, err
			}
		}
		if hasStudio(items) {
			return describeStudio(ctx, desc, req, items)
		}
		for _, id := range req.ids {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: id,
				Scope:  req.privilege(),
				Detail: fmt.Sprintf("winget %s %s", verb, id) + backendDetail(verb, id, req.backend),
			})
		}
		return desc, nil
	case "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it refreshes winget sources, use upgrade <id>... to upgrade packages")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "winget",
			Scope:  sdk.ScopeUser,
			Detail: "Refresh winget source indexes",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes winget at the given scope. On Windows the SDK runs user scope
// only from a non-elevated terminal and system scope only from an elevated one.
func (p *WingetPlugin) run(ctx context.Context, scope sdk.OperationScope, args ...string) error {
	if !p.IsAvailable() {
		return fmt.Errorf("%s", errMissingWinget)
	}
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: scope}, Name: "winget", Args: args},
		sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func main() {
	sdk.Serve(NewWingetPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
