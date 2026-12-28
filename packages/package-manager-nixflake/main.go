package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// defaultFlake qualifies bare package names, so "git" installs nixpkgs#git.
const defaultFlake = "nixpkgs"

// NixflakeItem is the per-item payload accepted by the Nix Flake plugin.
type NixflakeItem struct {
	sdk.PackagesItem `devex:"operands=install:flake|ensure-installed:flake"`

	Query string `json:"query,omitempty"`
}

func (i NixflakeItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i NixflakeItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// NixflakeSettings holds provider-wide settings for Nix Flake commands.
type NixflakeSettings struct {
	Query string `json:"query,omitempty"`
}

// NixflakePlugin implements the Nix Flake package manager over protocol v2.
type NixflakePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[NixflakeItem, NixflakeSettings]
}

// NewNixflakePlugin creates a new Nix Flake plugin wired for protocol v2.
func NewNixflakePlugin() *NixflakePlugin {
	// Every operation acts on the invoking user's profile or flake and must never elevate.
	user := &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-nixflake",
		Version:     version,
		Description: "Nix flake package manager",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"nix", "flake", "functional"},
		Provides:    []string{"nixflake"},
		Requires:    []string{},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Ensure packages are installed in the user profile", Usage: "Install requested flake installables not already present", Privilege: user},
			{Name: sdk.CommandUpgrade, Description: "Upgrade installed packages", Privilege: user},
			{Name: sdk.CommandIsInstalled, Description: "Check whether every package is installed", Privilege: user},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages into the user profile",
				Usage:       "Install flake installables; bare names resolve to nixpkgs#<name> (nix profile install)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall packages from the user profile",
				Usage:       "Remove profile elements by name (nix profile remove)",
				Privilege:   user,
			},
			{
				Name:        "update",
				Description: "Update flake inputs",
				Usage:       "Update every input of the flake in the current directory (nix flake update)",
				Privilege:   user,
			},
			{
				Name:        "search",
				Description: "Search for packages",
				Usage:       "Search nixpkgs by name or description (nix search nixpkgs)",
				Privilege:   user,
			},
			{
				Name:        sdk.CommandList,
				Description: "List packages",
				Usage:       "List packages installed in the user profile (nix profile list)",
				Privilege:   user,
			},
		},
	}

	plugin := &NixflakePlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "nix"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *NixflakePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[NixflakeItem, NixflakeSettings](info)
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
func (p *NixflakePlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *NixflakePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func collectNixflakePackages(items []NixflakeItem) ([]string, error) {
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

func nixflakeChanges(packages []string, action string) []sdk.Change {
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

func (p *NixflakePlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, settings NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectNixflakePackages(items); err != nil {
		return nil, err
	}
	installed, err := p.installedSet(ctx, sdk.NewRequest(sdk.CommandIsInstalled))
	if err != nil {
		return nil, err
	}
	var alreadyInstalled []sdk.Result
	var toInstall []NixflakeItem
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

func (p *NixflakePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, _ NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectNixflakePackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: nixflakeChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}

	fmt.Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	cmdArgs := []string{"profile", "install"}
	for _, pkg := range packages {
		cmdArgs = append(cmdArgs, installable(pkg))
	}
	if err := p.run(ctx, cc.Request, cmdArgs...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: nixflakeChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

func (p *NixflakePlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, _ NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectNixflakePackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: nixflakeChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}

	fmt.Printf("Removing packages: %s\n", strings.Join(packages, ", "))

	selectors, err := p.profileRemovalSelectors(ctx, cc.Request, packages)
	if err != nil {
		return nil, err
	}
	if err := p.run(ctx, cc.Request, append([]string{"profile", "remove"}, selectors...)...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: nixflakeChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

func (p *NixflakePlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, _ NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it updates every input of the flake in the current directory")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "nixflake", Status: sdk.StatusPlanned}}, nil
	}
	fmt.Println("Updating flake inputs...")
	if err := p.run(ctx, cc.Request, "flake", "update"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "nixflake", Status: sdk.StatusUpgraded}}, nil
}

func (p *NixflakePlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, settings NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	searchTerm, err := searchPhrase(items, settings)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Searching for: %s\n", searchTerm)

	if err := p.run(ctx, cc.Request, "search", defaultFlake, searchTerm); err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *NixflakePlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, _ NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := p.run(ctx, cc.Request, "profile", "list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "nixflake", Status: sdk.StatusInstalled}}, nil
}

// installable keeps explicit flake references (nixpkgs#git, github:o/r, ./path)
// and qualifies bare package names with the default flake.
func installable(pkg string) string {
	if strings.ContainsAny(pkg, "#:/") || strings.HasPrefix(pkg, ".") {
		return pkg
	}
	return defaultFlake + "#" + pkg
}

// run executes nix with the privilege advertised for req.
func (p *NixflakePlugin) run(ctx context.Context, req sdk.Request, args ...string) error {
	return p.runWithIO(ctx, req, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, args...)
}

func (p *NixflakePlugin) runWithIO(ctx context.Context, req sdk.Request, streams sdk.OperationIO, args ...string) error {
	privilege := sdk.PluginOperationPrivilege(p.Info(), req)
	if privilege == nil {
		return fmt.Errorf("operation %s has no declared privilege", req.Command)
	}
	native, lookupErr := exec.LookPath("nix")
	if lookupErr != nil {
		return fmt.Errorf("nix is not available on this system; install Nix and enable the nix-command and flakes experimental features")
	}
	native, err := filepath.Abs(native)
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: *privilege, Name: native, Args: args, Dir: dir}, streams)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func searchPhrase(items []NixflakeItem, settings NixflakeSettings) (string, error) {
	var parts []string
	if strings.TrimSpace(settings.Query) != "" {
		parts = append(parts, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		if strings.TrimSpace(item.Query) != "" {
			parts = append(parts, strings.TrimSpace(item.Query))
			continue
		}
		for _, pkg := range item.effectivePackages() {
			if strings.TrimSpace(pkg) != "" {
				parts = append(parts, strings.TrimSpace(pkg))
			}
		}
	}
	searchTerm := strings.TrimSpace(strings.Join(parts, " "))
	if searchTerm == "" {
		return "", fmt.Errorf("no search term specified")
	}
	if strings.HasPrefix(searchTerm, "-") {
		return "", fmt.Errorf("search term must not start with '-'")
	}
	return searchTerm, nil
}

// Profile JSON changed from an indexed array (manifest v1/v2) to named
// elements (v3). Inspect the native tool's output rather than guessing by OS.
func removalSelectors(data []byte, args []string) ([]string, error) {
	var profile struct {
		Version  int             `json:"version"`
		Elements json.RawMessage `json:"elements"`
	}
	if err := json.Unmarshal(data, &profile); err != nil {
		return nil, fmt.Errorf("read Nix profile: %w", err)
	}
	if profile.Version == 3 {
		var elements map[string]json.RawMessage
		if err := json.Unmarshal(profile.Elements, &elements); err != nil || elements == nil {
			return nil, fmt.Errorf("invalid named Nix profile")
		}
		return args, nil
	}
	if profile.Version != 1 && profile.Version != 2 {
		return nil, fmt.Errorf("unsupported Nix profile version %d", profile.Version)
	}
	var elements []profileElement
	if err := json.Unmarshal(profile.Elements, &elements); err != nil {
		return nil, fmt.Errorf("read indexed Nix profile: %w", err)
	}
	return legacyRemovalSelectors(elements, args)
}

type profileElement struct {
	AttrPath string `json:"attrPath"`
}

func legacyRemovalSelectors(elements []profileElement, args []string) ([]string, error) {
	selectors := make([]string, 0, len(args))
	for _, arg := range args {
		// Preserve explicit legacy selectors (index, full attribute path, store path).
		if strings.Contains(arg, "/") || isProfileIndex(arg) {
			selectors = append(selectors, arg)
			continue
		}
		match := ""
		for _, element := range elements {
			if strings.HasSuffix(element.AttrPath, "."+arg) {
				if match != "" {
					return nil, fmt.Errorf("ambiguous profile name %q; use a full attribute path", arg)
				}
				match = element.AttrPath
			}
		}
		if match == "" && strings.Contains(arg, ".") {
			selectors = append(selectors, arg)
			continue
		}
		if match == "" {
			return nil, fmt.Errorf("profile element %q not found; use 'list' to inspect selectors", arg)
		}
		selectors = append(selectors, regexp.QuoteMeta(match))
	}
	return selectors, nil
}

func isProfileIndex(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// profileRemovalSelectors probes JSON support without treating metadata, lookup,
// authorization, or cancellation failures as evidence of an older Nix release.
func (p *NixflakePlugin) profileRemovalSelectors(ctx context.Context, req sdk.Request, args []string) ([]string, error) {
	var metadata, diagnostic bytes.Buffer
	err := p.runWithIO(ctx, req, sdk.OperationIO{Stdout: &metadata, Stderr: &diagnostic}, "profile", "list", "--json")
	if !unsupportedProfileJSON(err, diagnostic.String()) {
		_, _ = io.Copy(os.Stderr, &diagnostic)
		if err != nil {
			return nil, err
		}
		return removalSelectors(metadata.Bytes(), args)
	}
	metadata.Reset()
	if err := p.runWithIO(ctx, req, sdk.OperationIO{Stdout: &metadata, Stderr: os.Stderr}, "profile", "list"); err != nil {
		return nil, err
	}
	elements, err := plainProfileElements(metadata.String())
	if err != nil {
		return nil, err
	}
	return legacyRemovalSelectors(elements, args)
}

func unsupportedProfileJSON(err error, diagnostic string) bool {
	var auth *sdk.AuthorizationError
	var native *exec.ExitError
	if errors.As(err, &auth) || !errors.As(err, &native) || native.ExitCode() != 1 {
		return false
	}
	// Nix 2.8 Args::parseCmdline emits this UsageError for unsupported flags.
	lines := strings.Split(strings.TrimSpace(diagnostic), "\n")
	if lines[0] != "error: unrecognised flag '--json'" {
		return false
	}
	return len(lines) == 1 || len(lines) == 2 && lines[1] == "Try 'nix --help' for more information."
}

// Nix 2.8 prints: index originalRef#attrPath resolvedRef#attrPath storePath...
// Validate the complete row before using its attribute path as a selector.
func plainProfileElements(data string) ([]profileElement, error) {
	var elements []profileElement
	seen := make(map[int]bool)
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		invalid := func() ([]profileElement, error) {
			return nil, fmt.Errorf("read plain Nix profile: malformed metadata row")
		}
		if len(fields) < 4 {
			return invalid()
		}
		index, err := strconv.Atoi(fields[0])
		if err != nil || !isProfileIndex(fields[0]) || seen[index] {
			return invalid()
		}
		seen[index] = true
		for _, output := range fields[3:] {
			if !strings.HasPrefix(output, "/nix/store/") || path.Base(output) == "store" || path.Clean(output) != output || strings.Contains(strings.TrimPrefix(output, "/nix/store/"), "/") {
				return invalid()
			}
		}
		if fields[1] == "-" && fields[2] == "-" {
			elements = append(elements, profileElement{})
			continue
		}
		original := strings.LastIndex(fields[1], "#")
		resolved := strings.LastIndex(fields[2], "#")
		if original <= 0 || resolved <= 0 || original == len(fields[1])-1 || fields[1][original+1:] != fields[2][resolved+1:] {
			return invalid()
		}
		elements = append(elements, profileElement{AttrPath: fields[1][original+1:]})
	}
	return elements, nil
}

// handleUpgrade selects the native selector syntax from the profile format.
func (p *NixflakePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []NixflakeItem, _ NixflakeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("upgrade takes no arguments")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "nixflake", Status: sdk.StatusPlanned}}, nil
	}
	var metadata, diagnostic bytes.Buffer
	err := p.runWithIO(ctx, cc.Request, sdk.OperationIO{Stdout: &metadata, Stderr: &diagnostic}, "profile", "list", "--json")
	if unsupportedProfileJSON(err, diagnostic.String()) {
		if err := p.run(ctx, cc.Request, "profile", "upgrade", ".*"); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "nixflake", Status: sdk.StatusUpgraded}}, nil
	}
	_, _ = io.Copy(os.Stderr, &diagnostic)
	if err != nil {
		return nil, err
	}
	if _, err := removalSelectors(metadata.Bytes(), nil); err != nil {
		return nil, err
	}
	var profile struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(metadata.Bytes(), &profile); err != nil {
		return nil, err
	}
	selector := ".*"
	if profile.Version == 3 {
		selector = "--all"
	}
	if err := p.run(ctx, cc.Request, "profile", "upgrade", selector); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "nixflake", Status: sdk.StatusUpgraded}}, nil
}

func (p *NixflakePlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []NixflakeItem, _ NixflakeSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-nixflake",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := collectNixflakePackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: installable(pkg),
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Install Nix flake installable %s", installable(pkg)),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := collectNixflakePackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Remove Nix profile element %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("upgrade takes no arguments")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "nixflake",
			Scope:  sdk.ScopeUser,
			Detail: "Upgrade all elements in the user's Nix profile",
		})
		return desc, nil
	case "update":
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it updates every input of the flake in the current directory")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: "nixflake",
			Scope:  sdk.ScopeUser,
			Detail: "Update flake inputs in the current directory",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func main() {
	sdk.Serve(NewNixflakePlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
