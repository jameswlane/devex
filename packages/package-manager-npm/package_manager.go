package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const pluginName = "package-manager-npm"

// NPMItem is the per-item payload accepted by the npm provider.
type NPMItem struct {
	sdk.ItemBase
	Package string `json:"package" devex:"required,description=npm package name to install globally"`
	Version string `json:"version,omitempty" devex:"description=Package version, range or dist-tag (default latest on install)"`
	// AllowScripts names dependencies whose install scripts npm may run. npm
	// 12 blocks install scripts it is not told to allow; the requested
	// package's own scripts are always allowed.
	AllowScripts []string `json:"allow_scripts,omitempty" devex:"description=Dependency packages whose install scripts npm may run (the requested package's own are always allowed)"`
}

// NPMSettings holds provider-wide settings under plugins.package-manager-npm.
type NPMSettings struct {
	sdk.SettingsBase
	Registry  string `json:"registry,omitempty" devex:"source=url,description=Custom npm registry URL"`
	GlobalDir string `json:"global_dir,omitempty" devex:"description=Global npm installation prefix directory"`
}

type resolvedNPMItem struct {
	id           string
	pkg          string
	version      string
	allowScripts []string
}

func (r resolvedNPMItem) spec() string {
	ver := r.version
	if ver == "" {
		ver = "latest"
	}
	return r.pkg + "@" + ver
}

func (i NPMItem) resolve() (resolvedNPMItem, error) {
	pkg := strings.TrimSpace(i.Package)
	ver := strings.TrimSpace(i.Version)
	if pkg == "" {
		fallback := ""
		if len(i.Packages) > 0 {
			fallback = strings.TrimSpace(i.Packages[0])
		} else if i.ID != "" {
			fallback = strings.TrimSpace(i.ID)
		}
		if fallback != "" {
			pkg, ver = splitPackageSpec(fallback, ver)
		}
	}
	if err := validateNPMPackageName(pkg); err != nil {
		return resolvedNPMItem{}, err
	}
	if ver != "" {
		if err := validateNPMVersion(ver); err != nil {
			return resolvedNPMItem{}, err
		}
	}
	allow := make([]string, 0, len(i.AllowScripts))
	for _, raw := range i.AllowScripts {
		name := strings.TrimSpace(raw)
		if err := validateNPMPackageName(name); err != nil {
			return resolvedNPMItem{}, fmt.Errorf("allow_scripts: %w", err)
		}
		allow = append(allow, name)
	}
	id := strings.TrimSpace(i.ID)
	if id == "" {
		id = pkg
	}
	return resolvedNPMItem{id: id, pkg: pkg, version: ver, allowScripts: allow}, nil
}

// splitPackageSpec splits "pkg@ver" or "@scope/pkg@ver" into package name and
// version, preserving an explicit version when already set.
func splitPackageSpec(raw, explicitVersion string) (string, string) {
	searchStart := 0
	if strings.HasPrefix(raw, "@") {
		slash := strings.IndexByte(raw, '/')
		if slash < 0 {
			return raw, explicitVersion
		}
		searchStart = slash + 1
	}
	at := strings.IndexByte(raw[searchStart:], '@')
	if at < 0 {
		return raw, explicitVersion
	}
	pkg := raw[:searchStart+at]
	ver := raw[searchStart+at+1:]
	if explicitVersion != "" {
		return pkg, explicitVersion
	}
	return pkg, ver
}

var (
	unscopedPkgRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	scopedPkgRegex   = regexp.MustCompile(`^@[a-zA-Z0-9][a-zA-Z0-9._-]*/[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	npmVersionRegex  = regexp.MustCompile(`^[a-zA-Z0-9^~][a-zA-Z0-9._+-]*$`)
)

func validateNPMPackageName(name string) error {
	if name == "" {
		return fmt.Errorf("package name cannot be empty")
	}
	if len(name) > 214 {
		return fmt.Errorf("package name %q exceeds maximum length of 214 characters", name)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid package name %q: must not start with '-'", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("invalid package name %q: must not contain '..'", name)
	}
	if strings.HasPrefix(name, "@") {
		if !scopedPkgRegex.MatchString(name) {
			return fmt.Errorf("invalid scoped package name %q", name)
		}
		return nil
	}
	if !unscopedPkgRegex.MatchString(name) {
		return fmt.Errorf("invalid package name %q", name)
	}
	return nil
}

func validateNPMVersion(ver string) error {
	if len(ver) > 128 {
		return fmt.Errorf("version %q exceeds maximum length", ver)
	}
	if strings.HasPrefix(ver, "-") || strings.Contains(ver, "..") || !npmVersionRegex.MatchString(ver) {
		return fmt.Errorf("invalid version %q", ver)
	}
	return nil
}

func validateNPMSettings(settings NPMSettings) error {
	if reg := strings.TrimSpace(settings.Registry); reg != "" {
		if strings.HasPrefix(reg, "-") {
			return fmt.Errorf("invalid registry URL %q: must not start with '-'", reg)
		}
		for _, r := range reg {
			if r <= 32 || r == 127 {
				return fmt.Errorf("invalid registry URL %q: contains whitespace or control characters", reg)
			}
		}
		parsed, err := url.Parse(reg)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			return fmt.Errorf("invalid registry URL %q: must be an http:// or https:// URL with a host", reg)
		}
	}
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		if strings.HasPrefix(dir, "-") {
			return fmt.Errorf("invalid global_dir %q: must not start with '-'", dir)
		}
		for _, r := range dir {
			if r == 0 || r < 32 {
				return fmt.Errorf("invalid global_dir %q: contains control characters", dir)
			}
		}
		for _, seg := range strings.FieldsFunc(dir, func(r rune) bool { return r == '/' || r == '\\' }) {
			if seg == ".." {
				return fmt.Errorf("invalid global_dir %q: path traversal ('..') is forbidden", dir)
			}
		}
	}
	return nil
}

func (p *NPMPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[NPMItem, NPMSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *NPMPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (p *NPMPlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *NPMPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	if req.Command == sdk.CommandIsInstalled || req.Command == sdk.CommandList {
		req.Options.DryRun = false // reading changes nothing, so a dry run gives the real answer
	}
	switch req.Command {
	case sdk.CommandDescribe, sdk.CommandSchema, sdk.CommandItemFromOperand:
		return p.provider.ExecuteRequest(ctx, req, emit)
	}
	if req.Options.Scope == string(sdk.ScopeSystem) {
		if err := sdk.UseOwnHome(); err != nil {
			return nil, err
		}
		return p.provider.ExecuteRequest(ctx, req, emit)
	}
	user, err := sdk.InvokingUser()
	if err != nil {
		return nil, err
	}
	asUser := user == nil || req.Options.DryRun || useUserNPM(ctx, user, req)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if asUser {
		if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emit); handled || err != nil {
			return results, err
		}
	} else if err := sdk.UseOwnHome(); err != nil {
		return nil, err
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func (p *NPMPlugin) resolveItems(items []NPMItem) ([]resolvedNPMItem, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	resolved := make([]resolvedNPMItem, 0, len(items))
	for _, item := range items {
		r, err := item.resolve()
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, r)
	}
	return resolved, nil
}

// handleEnsureInstalled verifies npm is available (with no items) or installs
// only the requested packages that are not yet installed globally.
func (p *NPMPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []NPMItem, settings NPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateNPMSettings(settings); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		if cc != nil && cc.Options.DryRun {
			return []sdk.Result{{Item: "npm", Status: sdk.StatusPlanned}}, nil
		}
		if _, err := p.ensureNPMAvailable(ctx, settings); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "npm", Status: sdk.StatusAlreadyInstalled}}, nil
	}

	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedResults(resolved, "install"), nil
	}
	extraPaths, err := p.ensureNPMAvailable(ctx, settings)
	if err != nil {
		return nil, err
	}

	matched, err := p.checkInstalled(ctx, settings, extraPaths, resolved)
	if err != nil {
		return nil, err
	}

	var missingItems []resolvedNPMItem
	itemMissing := make([]bool, len(resolved))
	for i, item := range resolved {
		if matched[i] == "" {
			missingItems = append(missingItems, item)
			itemMissing[i] = true
		}
	}

	if len(missingItems) > 0 {
		if err := p.checkNodeEngines(ctx, settings, extraPaths, missingItems); err != nil {
			return nil, err
		}
		if err := p.ensureWritablePrefix(ctx, settings, extraPaths); err != nil {
			return nil, err
		}
		args := buildNPMInstallArgs(settings, p.configuredAllowScripts(ctx, settings, extraPaths), missingItems)
		if err := p.runNPM(ctx, settings, extraPaths, args...); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		if !itemMissing[i] {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusAlreadyInstalled,
				Version: matched[i],
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusInstalled,
			Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: item.spec()}},
		})
	}
	return results, nil
}

// handleInstall installs global JavaScript packages via npm install -g.
func (p *NPMPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []NPMItem, settings NPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateNPMSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedResults(resolved, "install"), nil
	}
	extraPaths, err := p.ensureNPMAvailable(ctx, settings)
	if err != nil {
		return nil, err
	}
	if err := p.checkNodeEngines(ctx, settings, extraPaths, resolved); err != nil {
		return nil, err
	}
	if err := p.ensureWritablePrefix(ctx, settings, extraPaths); err != nil {
		return nil, err
	}

	args := buildNPMInstallArgs(settings, p.configuredAllowScripts(ctx, settings, extraPaths), resolved)
	if err := p.runNPM(ctx, settings, extraPaths, args...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusInstalled,
			Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: item.spec()}},
		})
	}
	return results, nil
}

// handleUninstall removes global JavaScript packages via npm uninstall -g.
func (p *NPMPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []NPMItem, settings NPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateNPMSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedResults(resolved, "remove"), nil
	}
	extraPaths, err := p.ensureNPMAvailable(ctx, settings)
	if err != nil {
		return nil, err
	}
	if err := p.ensureWritablePrefix(ctx, settings, extraPaths); err != nil {
		return nil, err
	}

	pkgs := make([]string, 0, len(resolved))
	for _, item := range resolved {
		pkgs = append(pkgs, item.pkg)
	}
	args := buildNPMArgs("uninstall", settings, false, pkgs...)
	if err := p.runNPM(ctx, settings, extraPaths, args...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusRemoved,
			Changes: []sdk.Change{{Kind: "package", Action: "removed", Name: item.pkg}},
		})
	}
	return results, nil
}

// handleUpgrade upgrades requested global packages to latest (or their pinned
// version), or runs npm update -g when no items are specified.
func (p *NPMPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []NPMItem, settings NPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateNPMSettings(settings); err != nil {
		return nil, err
	}

	var resolved []resolvedNPMItem
	if len(items) > 0 {
		var err error
		resolved, err = p.resolveItems(items)
		if err != nil {
			return nil, err
		}
	}

	if cc != nil && cc.Options.DryRun {
		if len(resolved) == 0 {
			return []sdk.Result{{Item: "npm", Status: sdk.StatusPlanned}}, nil
		}
		return plannedResults(resolved, "upgrade"), nil
	}
	extraPaths, err := p.ensureNPMAvailable(ctx, settings)
	if err != nil {
		return nil, err
	}
	if err := p.ensureWritablePrefix(ctx, settings, extraPaths); err != nil {
		return nil, err
	}

	if len(resolved) == 0 {
		args := buildNPMArgs("update", settings, true)
		if err := p.runNPM(ctx, settings, extraPaths, args...); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "npm", Status: sdk.StatusUpgraded}}, nil
	}

	if err := p.checkNodeEngines(ctx, settings, extraPaths, resolved); err != nil {
		return nil, err
	}
	args := buildNPMInstallArgs(settings, p.configuredAllowScripts(ctx, settings, extraPaths), resolved)
	if err := p.runNPM(ctx, settings, extraPaths, args...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusUpgraded,
			Changes: []sdk.Change{{Kind: "package", Action: "upgraded", Name: item.spec()}},
		})
	}
	return results, nil
}

// handleIsInstalled checks whether packages are installed globally using
// npm ls -g --json --depth=0.
func (p *NPMPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []NPMItem, settings NPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateNPMSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	extraPaths, err := p.ensureNPMAvailable(ctx, settings)
	if err != nil {
		return nil, err
	}

	matched, err := p.checkInstalled(ctx, settings, extraPaths, resolved)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		if matched[i] != "" {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusInstalled,
				Version: matched[i],
			})
		} else {
			results = append(results, sdk.Result{
				Item:   item.id,
				Status: sdk.StatusNotInstalled,
			})
		}
	}
	return results, nil
}

// handleList prints globally installed npm packages.
func (p *NPMPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []NPMItem, settings NPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := validateNPMSettings(settings); err != nil {
		return nil, err
	}
	extraPaths, err := p.ensureNPMAvailable(ctx, settings)
	if err != nil {
		return nil, err
	}

	installed, err := p.listInstalled(ctx, settings, extraPaths)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(installed))
	for name := range installed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ver := installed[name]
		if ver != "" {
			p.logger.Printf("%s@%s\n", name, ver)
		} else {
			p.logger.Printf("%s\n", name)
		}
	}
	return []sdk.Result{{Item: "npm", Status: sdk.StatusInstalled}}, nil
}

func (p *NPMPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []NPMItem, settings NPMSettings) (sdk.Description, error) {
	if err := validateNPMSettings(settings); err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        pluginName,
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}

	switch targetCommand {
	case sdk.CommandEnsureInstalled:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "npm",
				Scope:  sdk.ScopeUser,
				Detail: "Verify npm is available from the configured Node.js runtime",
			})
			return desc, nil
		}
		resolved, err := p.resolveItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: item.spec(),
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Ensure global npm package %s is installed", item.spec()),
			})
		}
		return desc, nil
	case sdk.CommandInstall:
		resolved, err := p.resolveItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: item.spec(),
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Install global npm package %s", item.spec()),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		resolved, err := p.resolveItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: item.pkg,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Uninstall global npm package %s", item.pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "npm",
				Scope:  sdk.ScopeUser,
				Detail: "Upgrade all global npm packages",
			})
			return desc, nil
		}
		resolved, err := p.resolveItems(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: item.spec(),
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Upgrade global npm package %s", item.spec()),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

type npmListOutput struct {
	Dependencies map[string]struct {
		Version string `json:"version"`
	} `json:"dependencies"`
	Error *struct {
		Code    string `json:"code"`
		Summary string `json:"summary"`
	} `json:"error"`
}

func parseNPMListJSON(raw []byte) (map[string]string, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]string{}, "", nil
	}
	var parsed npmListOutput
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, "", err
	}
	if parsed.Error != nil && parsed.Error.Code != "" {
		return map[string]string{}, parsed.Error.Code, nil
	}
	installed := make(map[string]string, len(parsed.Dependencies))
	for name, dep := range parsed.Dependencies {
		// A dangling global link lists the name without a version.
		if dep.Version != "" {
			installed[name] = dep.Version
		}
	}
	return installed, "", nil
}

func (p *NPMPlugin) listInstalled(ctx context.Context, settings NPMSettings, extraPaths []string) (map[string]string, error) {
	args := buildNPMArgs("ls", settings, false, "--json", "--depth=0")
	stdout, stderr, runErr := p.runNPMOutput(ctx, settings, extraPaths, args...)
	if runErr != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	installed, errCode, parseErr := parseNPMListJSON(stdout)
	if parseErr == nil {
		// An empty or nonexistent global prefix reports ENOENT: nothing is installed there yet.
		if errCode == "ENOENT" {
			return map[string]string{}, nil
		}
		// npm ls may exit non-zero for peer/extraneous warnings while still emitting valid JSON dependencies.
		if errCode == "" && (runErr == nil || len(installed) > 0) {
			return installed, nil
		}
		if runErr == nil && errCode == "" {
			return installed, nil
		}
	}
	if runErr != nil {
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return nil, fmt.Errorf("npm ls -g failed: %w: %s", runErr, msg)
		}
		return nil, fmt.Errorf("npm ls -g failed: %w", runErr)
	}
	return nil, fmt.Errorf("failed to parse npm ls -g --json output: %w", parseErr)
}

// checkInstalled returns the matching installed version (or "" for a mismatch)
// for each item. Tag lookups are shared only within this request.
func (p *NPMPlugin) checkInstalled(ctx context.Context, settings NPMSettings, extraPaths []string, items []resolvedNPMItem) ([]string, error) {
	installed, err := p.listInstalled(ctx, settings, extraPaths)
	if err != nil {
		return nil, err
	}
	tags := make(map[string]*semver.Version)
	matched := make([]string, len(items))
	for i, item := range items {
		got := installed[item.pkg]
		if got == "" || item.version == "" {
			matched[i] = got
			continue
		}
		if isVersionRange(item.version) {
			if matchesRange(got, item.version) {
				matched[i] = got
			}
			continue
		}
		want, err := semver.StrictNewVersion(strings.TrimPrefix(item.version, "v"))
		if err != nil {
			spec := item.spec()
			want = tags[spec]
			if want == nil {
				want, err = p.resolveTag(ctx, settings, extraPaths, spec)
				if err != nil {
					return nil, err
				}
				tags[spec] = want
			}
		}
		// npm ignores build metadata when comparing exact versions.
		v, err := semver.StrictNewVersion(got)
		if err == nil && v.Equal(want) {
			matched[i] = got
		}
	}
	return matched, nil
}

func (p *NPMPlugin) resolveTag(ctx context.Context, settings NPMSettings, extraPaths []string, spec string) (*semver.Version, error) {
	// -g reads the registry a global install uses, not a project's .npmrc.
	args := []string{"view", "-g", spec, "version"}
	if reg := strings.TrimSpace(settings.Registry); reg != "" {
		args = append(args, "--registry", reg)
	}
	stdout, stderr, err := p.runNPMOutput(ctx, settings, extraPaths, args...)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %s with npm view: check the tag, registry and network connection: %w", spec, commandError(err, stdout, stderr))
	}
	v, err := semver.StrictNewVersion(strings.TrimSpace(string(stdout)))
	if err != nil {
		return nil, commandError(fmt.Errorf("cannot resolve %s: npm view returned an invalid version, check the tag and registry", spec), stdout, nil)
	}
	return v, nil
}

// checkNodeEngines fails before npm installs a package whose engines.node
// excludes the node first on PATH, which runs the package's commands. npm only
// warns (EBADENGINE), and the package then fails when it runs (#984). Without
// a node on PATH, or with a version or range it cannot read, it lets npm go on.
func (p *NPMPlugin) checkNodeEngines(ctx context.Context, settings NPMSettings, extraPaths []string, items []resolvedNPMItem) error {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		return nil //nolint:nilerr // without a node to compare, npm decides
	}
	cmd := sdk.NewCommandContext(ctx, nodePath, "--version")
	cmd.Env = buildNPMEnv(settings, extraPaths)
	out, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		return nil //nolint:nilerr // without a node version to compare, npm decides
	}
	node, err := semver.NewVersion(strings.TrimSpace(string(out)))
	if err != nil || node.Prerelease() != "" {
		// npm compares a prerelease node by rules Masterminds does not share.
		return nil //nolint:nilerr // without a node version to compare, npm decides
	}
	for _, item := range items {
		if !namesOneVersion(item.version) {
			continue
		}
		args := []string{"view", "-g", item.spec(), "engines.node", "--json"}
		if reg := strings.TrimSpace(settings.Registry); reg != "" {
			args = append(args, "--registry", reg)
		}
		stdout, _, err := p.runNPMOutput(ctx, settings, extraPaths, args...)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			// npm install reports registry and network errors itself.
			continue
		}
		want := enginesNodeRange(stdout)
		if !simpleEngineRange.MatchString(want) {
			continue
		}
		constraint, err := semver.NewConstraint(want)
		if err != nil {
			continue
		}
		if constraint.Check(node) {
			continue
		}
		return nodeEngineError(item.spec(), want, nodePath, node.Original())
	}
	return nil
}

func nodeEngineError(spec, want, nodePath, got string) error {
	return fmt.Errorf(
		"%s needs Node.js %s, but the node first on PATH (%s) is %s; put a Node.js that satisfies it first on PATH (for example activate mise, which manages the Node.js DevEx installs) or upgrade that Node.js, then retry",
		spec, want, nodePath, got,
	)
}

// distTag matches a plain dist-tag such as latest, next or beta: a letter
// that cannot start an npm range (v, x, X), then letters, digits, dots, dashes.
var distTag = regexp.MustCompile(`^[a-uwyzA-WYZ][A-Za-z0-9._-]*$`)

// simpleEngineRange matches an engines.node range of plain comparators on
// numeric versions (">=20.19.0 || >=22.12.0", "^24", "<25"), which
// Masterminds compares as node-semver does for a release node. Wildcards,
// hyphen ranges and loose syntax are left to the package manager.
var simpleEngineRange = regexp.MustCompile(`^(?:>=|<=|>|<|=|\^|~)?\d+(?:\.\d+){0,2}(?:(?: +| *\|\| *)(?:>=|<=|>|<|=|\^|~)?\d+(?:\.\d+){0,2})*$`)

// namesOneVersion reports whether a version names one release: none (latest),
// an exact version or a plain dist-tag. For anything npm may read as a range,
// the package manager picks a version whose engines match the node, so there
// is nothing to check up front.
func namesOneVersion(version string) bool {
	if version == "" || distTag.MatchString(version) {
		return true
	}
	_, err := semver.StrictNewVersion(strings.TrimPrefix(version, "v"))
	return err == nil
}

// enginesNodeRange reads `npm view <spec> engines.node --json`: a string for
// one version, and nothing when it declares no engines.node. A list (several
// versions) is not checked: the package manager picks among them.
func enginesNodeRange(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return strings.TrimSpace(one)
	}
	return ""
}

func commandError(err error, stdout, stderr []byte) error {
	detail := strings.TrimSpace(string(stderr))
	if detail == "" {
		detail = strings.TrimSpace(string(stdout))
	}
	if detail == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, detail)
}

// Masterminds also accepts npm tags like v1-lts and 1.x.2 as constraints.
// Only full versions can carry a prerelease or build suffix in an npm range.
var partialRange = regexp.MustCompile(`^[~^]?v?(?:[xX](?:\.[xX]){0,2}|(?:0|[1-9]\d*)(?:\.[xX]){0,2}|(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:\.[xX])?)$`)

func isVersionRange(want string) bool {
	if partialRange.MatchString(want) {
		return true
	}
	if !strings.HasPrefix(want, "^") && !strings.HasPrefix(want, "~") {
		return false
	}
	_, err := semver.StrictNewVersion(strings.TrimPrefix(want[1:], "v"))
	return err == nil
}

func matchesRange(got, want string) bool {
	v, err := semver.StrictNewVersion(got)
	if err != nil {
		return false
	}
	baseVersion := strings.TrimLeft(want, "^~v")
	if strings.HasPrefix(baseVersion, "x") || strings.HasPrefix(baseVersion, "X") {
		return v.Prerelease() == ""
	}
	constraint, err := semver.NewConstraint(want)
	if err != nil || !constraint.Check(v) {
		return false
	}
	// npm only admits prereleases on the exact major.minor.patch named in the range.
	if v.Prerelease() != "" {
		base, err := semver.StrictNewVersion(baseVersion)
		if err != nil || base.Prerelease() == "" || base.Major() != v.Major() || base.Minor() != v.Minor() || base.Patch() != v.Patch() {
			return false
		}
	}
	// Masterminds treats ~0.0.0 as unbounded. npm keeps it below 0.1.0.
	if strings.HasPrefix(want, "~") && strings.HasPrefix(baseVersion, "0.0.0") {
		return v.Major() == 0 && v.Minor() == 0
	}
	return true
}

func buildNPMArgs(subcommand string, settings NPMSettings, includeRegistry bool, extra ...string) []string {
	args := []string{subcommand, "-g"}
	if includeRegistry {
		if reg := strings.TrimSpace(settings.Registry); reg != "" {
			args = append(args, "--registry", reg)
		}
	}
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		args = append(args, "--prefix", expandHomePath(dir))
	}
	args = append(args, extra...)
	return args
}

// buildNPMInstallArgs builds `npm install -g` for the given items. npm 12
// blocks install scripts that allow-scripts does not cover, so each requested
// package's own scripts (Junie's postinstall, for example) are allowed, plus
// the dependencies an item lists in allow_scripts (MiniMax Code's
// better-sqlite3 native build). A command-line --allow-scripts replaces the
// user's configured allow-scripts, so configured entries are passed too.
// Older npm accepts the flag and runs every script anyway.
func buildNPMInstallArgs(settings NPMSettings, configured []string, items []resolvedNPMItem) []string {
	seen := make(map[string]bool)
	var extra []string
	allow := func(name string) {
		if !seen[name] {
			seen[name] = true
			extra = append(extra, "--allow-scripts="+name)
		}
	}
	for _, name := range configured {
		allow(name)
	}
	for _, item := range items {
		allow(item.pkg)
		for _, dep := range item.allowScripts {
			allow(dep)
		}
	}
	for _, item := range items {
		extra = append(extra, item.spec())
	}
	return buildNPMArgs("install", settings, true, extra...)
}

// configuredAllowScripts returns the allow-scripts entries from the user's or
// global npm config (.npmrc or npm_config_allow_scripts). npm before 12 has no such
// setting and prints nothing.
func (p *NPMPlugin) configuredAllowScripts(ctx context.Context, settings NPMSettings, extraPaths []string) []string {
	// -g reads the config a global install uses, not a project's .npmrc.
	stdout, _, err := p.runNPMOutput(ctx, settings, extraPaths, "config", "get", "-g", "allow-scripts")
	if err != nil {
		return nil
	}
	var names []string
	// Entries are comma-separated; one may hold spaces ("pkg@1.0.0 || 1.0.1").
	for _, field := range strings.Split(strings.TrimSpace(string(stdout)), ",") {
		field = strings.TrimSpace(field)
		if field != "" && field != "undefined" && field != "null" {
			names = append(names, field)
		}
	}
	return names
}

// ensureNPMAvailable picks the npm to run. The npm of the Node.js runtime mise
// manages (the one a DevEx stack installs) comes first, even when a distro
// Node.js puts another npm earlier on PATH, as long as its shim resolves to a
// runtime here; otherwise the npm on PATH is used.
func (p *NPMPlugin) ensureNPMAvailable(ctx context.Context, settings NPMSettings) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	original := os.Getenv("PATH")
	var extraPaths []string
	var checkedDir string
	var probeErr error
	if dirs := findMiseShimsWithNPM(); len(dirs) > 0 {
		checkedDir = dirs[0]
		probeErr = probeMiseShim(ctx, executablePath(checkedDir, "npm"), "npm", settings, dirs)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if probeErr == nil {
			prependToProcessPath(dirs)
			extraPaths = dirs
		}
	}

	npm, err := exec.LookPath("npm")
	if err != nil {
		if probeErr != nil {
			return nil, probeErr
		}
		return nil, fmt.Errorf("npm is not available on this system; install Node.js first (for example: devex install Node.js)")
	}
	// LookPath can find the very shim we just probed, even through a symlink.
	dir := filepath.Dir(npm)
	if isMiseShimDir(dir) {
		if !sameDir(dir, checkedDir) {
			probeErr = probeMiseShim(ctx, npm, "npm", settings, nil)
		}
		if probeErr != nil {
			if err := moveShimLast(ctx, "npm", dir, probeErr); err != nil {
				return nil, err
			}
		}
	}
	if err := checkNodeShim(ctx, settings); err != nil {
		_ = os.Setenv("PATH", original)
		return nil, err
	}
	return extraPaths, nil
}

func prependToProcessPath(dirs []string) {
	if len(dirs) == 0 {
		return
	}
	current := os.Getenv("PATH")
	prefix := strings.Join(dirs, string(os.PathListSeparator))
	if current != "" {
		_ = os.Setenv("PATH", prefix+string(os.PathListSeparator)+current)
	} else {
		_ = os.Setenv("PATH", prefix)
	}
}

func findMiseShimsWithNPM() []string {
	home, _ := os.UserHomeDir()
	shimsDirs := miseShimDirs(runtime.GOOS, os.Getenv, home)
	for _, dir := range shimsDirs {
		if hasExecutable(dir, "npm") {
			// Keep the mise PATH already has, as the mise provider does;
			// look in its install dirs only when PATH has none yet.
			if _, err := exec.LookPath("mise"); err == nil {
				return []string{dir}
			}
			return append([]string{dir}, miseBinDirs(runtime.GOOS, os.Getenv, home)...)
		}
	}
	return nil
}

// miseBinDirs lists where an installed mise may live that PATH may not include
// yet: mise's shims run mise itself, so it must be on their PATH. mise's
// installers put it in ~/.local/bin; on Windows, winget links it into
// WinGet\Links or puts its package's own bin directory on PATH for new
// terminals only.
func miseBinDirs(goos string, getenv func(string) string, home string) []string {
	var dirs []string
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	if goos == "windows" {
		if local := strings.TrimSpace(getenv("LOCALAPPDATA")); local != "" {
			winget := filepath.Join(local, "Microsoft", "WinGet")
			dirs = append(dirs, filepath.Join(winget, "Links"))
			if pkgs, err := filepath.Glob(filepath.Join(winget, "Packages", "jdx.mise_*", "mise", "bin")); err == nil {
				dirs = append(dirs, pkgs...)
			}
		}
	}
	return dirs
}

// miseShimDirs lists where mise keeps its shims, in mise's own order:
// MISE_SHIMS_DIR, then the shims dir under MISE_DATA_DIR, XDG_DATA_HOME/mise
// on every platform, and the platform default (%LOCALAPPDATA%\mise on
// Windows, ~/.local/share/mise elsewhere).
func miseShimDirs(goos string, getenv func(string) string, home string) []string {
	var dirs []string
	if dir := strings.TrimSpace(getenv("MISE_SHIMS_DIR")); dir != "" {
		dirs = append(dirs, dir)
	}
	if dir := strings.TrimSpace(getenv("MISE_DATA_DIR")); dir != "" {
		dirs = append(dirs, filepath.Join(dir, "shims"))
	}
	if xdg := strings.TrimSpace(getenv("XDG_DATA_HOME")); xdg != "" {
		dirs = append(dirs, filepath.Join(xdg, "mise", "shims"))
	}
	if goos == "windows" {
		if local := strings.TrimSpace(getenv("LOCALAPPDATA")); local != "" {
			dirs = append(dirs, filepath.Join(local, "mise", "shims"))
		} else if home != "" {
			dirs = append(dirs, filepath.Join(home, "AppData", "Local", "mise", "shims"))
		}
	} else if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "mise", "shims"))
	}
	return dirs
}

func hasExecutable(dir, name string) bool {
	return executablePath(dir, name) != ""
}

// executablePath returns the path of the executable name in dir, trying the
// Windows extensions mise shims use, or "" when there is none.
func executablePath(dir, name string) string {
	candidates := []string{filepath.Join(dir, name)}
	if runtime.GOOS == "windows" {
		// Windows cannot start the extensionless script mise's file shim mode
		// writes beside npm.cmd.
		candidates = []string{
			filepath.Join(dir, name+".exe"),
			filepath.Join(dir, name+".cmd"),
			filepath.Join(dir, name+".bat"),
		}
	}
	for _, path := range candidates {
		info, err := os.Stat(path) // #nosec G703 -- only checks whether an executable exists
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	return ""
}

func (p *NPMPlugin) ensureWritablePrefix(ctx context.Context, settings NPMSettings, extraPaths []string) error {
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		target := expandHomePath(dir)
		if !isPathWritable(target) {
			return prefixNotWritableError(target)
		}
		return nil
	}
	stdout, _, err := p.runNPMOutput(ctx, settings, extraPaths, "prefix", "-g")
	if err != nil {
		// If prefix inspection fails on a minimal/custom npm setup, let the
		// real npm command run and wrap any EACCES error if it occurs.
		return nil //nolint:nilerr // the npm command that follows reports a real failure
	}
	prefix := strings.TrimSpace(string(stdout))
	if prefix == "" {
		return nil
	}
	target := prefix
	nodeModules := filepath.Join(prefix, "lib", "node_modules")
	libDir := filepath.Join(prefix, "lib")
	if _, statErr := os.Stat(nodeModules); statErr == nil {
		target = nodeModules
	} else if _, statErr := os.Stat(libDir); statErr == nil {
		target = libDir
	}
	if !isPathWritable(target) {
		return prefixNotWritableError(prefix)
	}
	return nil
}

func prefixNotWritableError(prefix string) error {
	return fmt.Errorf(
		"npm global prefix %q is not writable. Set plugins.package-manager-npm.global_dir to a user-writable directory (for example ~/.local) or install a user-level Node.js runtime via mise",
		prefix,
	)
}

func isPathWritable(target string) bool {
	dir := filepath.Clean(target)
	for {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return false
			}
			f, createErr := os.CreateTemp(dir, ".devex-npm-write-check-*")
			if createErr != nil {
				return false
			}
			name := f.Name()
			_ = f.Close()
			_ = os.Remove(name)
			return true
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func (p *NPMPlugin) runNPM(ctx context.Context, settings NPMSettings, extraPaths []string, args ...string) error {
	cmd := sdk.NewCommandContext(ctx, "npm", args...)
	cmd.Env = buildNPMEnv(settings, extraPaths)
	var stderr bytes.Buffer
	cmd.Stdout = os.Stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stderr.Len() > 0 {
		_, _ = os.Stderr.Write(stderr.Bytes())
	}
	if err != nil {
		errText := stderr.String()
		if isPermissionError(errText) {
			prefix := strings.TrimSpace(settings.GlobalDir)
			if prefix == "" {
				prefix = "default npm global prefix"
			}
			return fmt.Errorf("%w: %s", prefixNotWritableError(prefix), strings.TrimSpace(errText))
		}
		if msg := strings.TrimSpace(errText); msg != "" {
			return fmt.Errorf("npm %s failed: %w: %s", args[0], err, msg)
		}
		return fmt.Errorf("npm %s failed: %w", args[0], err)
	}
	// mise's Node prefix may be off PATH. Refresh its shims only after a
	// successful global change, leaving read-only queries in runNPMOutput alone.
	if len(extraPaths) > 0 {
		reshimMise(ctx, cmd.Env)
	}
	return nil
}

func reshimMise(ctx context.Context, env []string) {
	mise, err := exec.LookPath("mise")
	if err == nil {
		cmd := sdk.NewCommandContext(ctx, mise, "reshim")
		cmd.Env = env
		err = cmd.Run()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: npm succeeded but mise shims could not be refreshed (%v). Please run \"mise reshim\".\n", err)
	}
}

func (p *NPMPlugin) runNPMOutput(ctx context.Context, settings NPMSettings, extraPaths []string, args ...string) ([]byte, []byte, error) {
	cmd := sdk.NewCommandContext(ctx, "npm", args...)
	cmd.Env = buildNPMEnv(settings, extraPaths)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func buildNPMEnv(settings NPMSettings, extraPaths []string) []string {
	var overrides []string
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		overrides = append(overrides, "npm_config_prefix="+expandHomePath(dir))
	}
	if len(extraPaths) > 0 {
		currentPath := os.Getenv("PATH")
		prefix := strings.Join(extraPaths, string(os.PathListSeparator))
		if currentPath != "" {
			overrides = append(overrides, "PATH="+prefix+string(os.PathListSeparator)+currentPath)
		} else {
			overrides = append(overrides, "PATH="+prefix)
		}
	}
	return mergeEnv(os.Environ(), overrides)
}

func mergeEnv(base, overrides []string) []string {
	if len(overrides) == 0 {
		return base
	}
	keys := make(map[string]bool, len(overrides))
	for _, entry := range overrides {
		if k, _, ok := strings.Cut(entry, "="); ok {
			keys[k] = true
		}
	}
	merged := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		if k, _, ok := strings.Cut(entry, "="); ok && keys[k] {
			continue
		}
		merged = append(merged, entry)
	}
	return append(merged, overrides...)
}

func isPermissionError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "eacces") ||
		strings.Contains(lower, "eperm") ||
		strings.Contains(lower, "permission denied")
}

func expandHomePath(raw string) string {
	if raw == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return raw
	}
	if strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, raw[2:])
		}
	}
	return raw
}

func plannedResults(items []resolvedNPMItem, action string) []sdk.Result {
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		target := item.spec()
		if action == "remove" {
			target = item.pkg
		}
		results = append(results, sdk.Result{
			Item:    item.id,
			Status:  sdk.StatusPlanned,
			Changes: []sdk.Change{{Kind: "package", Action: action, Name: target}},
		})
	}
	return results
}
