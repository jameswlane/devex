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

const (
	errMissingMas = "mas is not installed; install it with Homebrew (brew install mas), then retry"
	// The App Store keeps no local package index, so there is nothing to refresh.
	errUpdateUnsupported = "mas has no package index to refresh; use upgrade <app-id>... to install pending App Store updates"
	// mas cannot sign in on current macOS releases; the App Store app owns the session.
	signInHint = "mas needs an Apple Account signed in to the App Store app (open App Store and choose Sign In; mas cannot sign in for you), and install only installs apps this account already got from the App Store"
)

// MasItem is the per-item payload accepted by the Mac App Store plugin.
type MasItem struct {
	sdk.PackagesItem
	Query string `json:"query,omitempty"`
}

func (i MasItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i MasItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// MasSettings holds provider-wide settings for mas commands.
type MasSettings struct {
	Query string `json:"query,omitempty"`
}

// MasPlugin implements the Mac App Store package manager through mas over protocol v2.
type MasPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[MasItem, MasSettings]
}

// NewMasPlugin creates a new Mac App Store plugin wired for protocol v2.
func NewMasPlugin() *MasPlugin {
	system := &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-mas",
		Version:     version,
		Description: "Mac App Store package manager (mas)",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"mas", "app-store", "macos"},
		Provides:    []string{"mas"},
		Roles:       []string{"desktop-apps"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure App Store apps are installed by app ID",
				Usage:       "Install any requested App Store apps not already installed",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install App Store apps by app ID",
				Usage:       "Install apps this Apple Account already got from the App Store (mas install <app-id>...)",
				Privilege:   system,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether every app is installed",
				Usage:       "Check installed apps by app ID (mas list <app-id>)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall App Store apps by app ID",
				Usage:       "Uninstall apps installed from the App Store (mas uninstall <app-id>...)",
				Privilege:   system,
			},
			{
				Name:        "update",
				Description: "Refresh package metadata (unsupported)",
				Usage:       "Unsupported: the App Store has no local index; use upgrade",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade selected App Store apps",
				Usage:       "Install pending updates for the given app IDs (mas upgrade <app-id>...)",
				Privilege:   system,
			},
			{
				Name:        "search",
				Description: "Search the App Store",
				Usage:       "Search the App Store by name (mas search <term>...)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed App Store apps",
				Usage:       "List apps installed from the App Store (mas list)",
				Privilege:   user,
			},
		},
	}

	plugin := &MasPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "mas"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *MasPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[MasItem, MasSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle("update", p.handleUpdate)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *MasPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *MasPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectAppIDs(items []MasItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no app IDs specified")
	}
	seen := make(map[string]bool)
	var ids []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("invalid App Store app ID %q: use the numeric ID from the app's App Store URL (for example 497799835 for Xcode) or from mas search", item.ID)
		}
		for _, id := range pkgs {
			if !isAppID(id) {
				return nil, fmt.Errorf("invalid App Store app ID %q: use the numeric ID from the app's App Store URL (for example 497799835 for Xcode) or from mas search", id)
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no app IDs specified")
	}
	return ids, nil
}

func masChanges(ids []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(ids))
	for _, id := range ids {
		changes = append(changes, sdk.Change{
			Kind:   "app",
			Action: action,
			Name:   id,
		})
	}
	return changes
}

func (p *MasPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []MasItem, settings MasSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectAppIDs(items); err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("%s", errMissingMas)
	}

	var alreadyInstalled []sdk.Result
	var toInstall []MasItem
	for _, item := range items {
		allPresent := true
		for _, id := range item.effectivePackages() {
			present, err := p.isAppInstalled(ctx, id)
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
	installedResults, err := p.handleInstall(ctx, cc, toInstall, settings)
	return append(alreadyInstalled, installedResults...), err
}

func (p *MasPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []MasItem, _ MasSettings) ([]sdk.Result, error) {
	return p.handleStoreOperation(ctx, cc, "install", sdk.StatusInstalled, "installed", "install", items)
}

func (p *MasPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []MasItem, _ MasSettings) ([]sdk.Result, error) {
	return p.handleStoreOperation(ctx, cc, "upgrade", sdk.StatusUpgraded, "upgraded", "upgrade", items)
}

func (p *MasPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []MasItem, _ MasSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, err := collectAppIDs(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: masChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}
	if err := p.run(ctx, cc.Request, append([]string{"uninstall"}, ids...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: masChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *MasPlugin) handleUpdate(_ context.Context, _ *sdk.CommandContext, _ []MasItem, _ MasSettings) ([]sdk.Result, error) {
	return nil, fmt.Errorf("%s", errUpdateUnsupported)
}

// handleStoreOperation runs an App Store download, which needs a signed-in
// Apple Account. A native failure keeps mas's output and exit status and adds
// the sign-in prerequisite, because mas reports a missing session only through
// Apple's own (often generic) errors.
func (p *MasPlugin) handleStoreOperation(ctx context.Context, cc *sdk.CommandContext, verb string, doneStatus sdk.ResultStatus, doneAction, planAction string, items []MasItem) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ids, err := collectAppIDs(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: masChanges(item.effectivePackages(), planAction),
			})
		}
		return results, nil
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("%s", errMissingMas)
	}

	fmt.Printf("Running mas %s: %s\n", verb, strings.Join(ids, ", "))

	var stderr bytes.Buffer
	err = p.runWithIO(ctx, cc.Request, os.Stdout, io.MultiWriter(os.Stderr, &stderr), append([]string{verb}, ids...)...)
	if err != nil && ctx.Err() == nil && !isAuthorization(err) {
		return nil, fmt.Errorf("mas %s failed; %s: %w", verb, signInHint, err)
	}
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  doneStatus,
			Changes: masChanges(item.effectivePackages(), doneAction),
		})
	}
	return results, nil
}

func (p *MasPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []MasItem, settings MasSettings) ([]sdk.Result, error) {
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
	if err := p.run(ctx, cc.Request, append([]string{"search"}, terms...)...); err != nil {
		return nil, err
	}
	return cc.ItemResults(strings.Join(terms, " "), sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *MasPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []MasItem, _ MasSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed <app-id> to check specific apps")
	}
	if err := p.run(ctx, cc.Request, "list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "mas", Status: sdk.StatusInstalled}}, nil
}

func (p *MasPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []MasItem, _ MasSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-mas",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		ids, err := collectAppIDs(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, id := range ids {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: id,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install Mac App Store app %s", id),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		ids, err := collectAppIDs(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, id := range ids {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: id,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Uninstall Mac App Store app %s", id),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		ids, err := collectAppIDs(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, id := range ids {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: id,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Upgrade Mac App Store app %s", id),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// run executes mas with the privilege advertised for req.
func (p *MasPlugin) run(ctx context.Context, req sdk.Request, args ...string) error {
	return p.runWithIO(ctx, req, os.Stdout, os.Stderr, args...)
}

// runWithIO is run with caller-supplied output streams.
func (p *MasPlugin) runWithIO(ctx context.Context, req sdk.Request, stdout, stderr io.Writer, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	if !p.IsAvailable() {
		return fmt.Errorf("%s", errMissingMas)
	}
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: *privilege, Name: "mas", Args: args}, sdk.OperationIO{Stdin: os.Stdin, Stdout: stdout, Stderr: stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func isAppID(id string) bool {
	if id == "" || len(id) > 19 || id[0] == '0' {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func main() {
	sdk.Serve(NewMasPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
