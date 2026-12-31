package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const pluginName = "package-manager-pnpm"

// PNPMItem is the per-item payload accepted by the pnpm provider.
type PNPMItem struct {
	sdk.ItemBase
	Package string `json:"package" devex:"required,description=npm package name to install globally"`
	Version string `json:"version,omitempty" devex:"description=Package version, range or dist-tag (default latest on install)"`
}

// PNPMSettings holds provider-wide settings under plugins.package-manager-pnpm.
type PNPMSettings struct {
	sdk.SettingsBase
	Registry  string `json:"registry,omitempty" devex:"source=url,description=Custom npm registry URL"`
	GlobalDir string `json:"global_dir,omitempty" devex:"description=pnpm global directory and PNPM_HOME path"`
}

type resolvedPNPMItem struct {
	id      string
	pkg     string
	version string
}

func (r resolvedPNPMItem) spec() string {
	ver := r.version
	if ver == "" {
		ver = "latest"
	}
	return r.pkg + "@" + ver
}

func (i PNPMItem) resolve() (resolvedPNPMItem, error) {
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
	if err := validatePNPMPackageName(pkg); err != nil {
		return resolvedPNPMItem{}, err
	}
	if ver != "" {
		if err := validatePNPMVersion(ver); err != nil {
			return resolvedPNPMItem{}, err
		}
	}
	id := strings.TrimSpace(i.ID)
	if id == "" {
		id = pkg
	}
	return resolvedPNPMItem{id: id, pkg: pkg, version: ver}, nil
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
	pnpmVersionRegex = regexp.MustCompile(`^[a-zA-Z0-9^~][a-zA-Z0-9._+-]*$`)
)

func validatePNPMPackageName(name string) error {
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

func validatePNPMVersion(ver string) error {
	if len(ver) > 128 {
		return fmt.Errorf("version %q exceeds maximum length", ver)
	}
	if strings.HasPrefix(ver, "-") || strings.Contains(ver, "..") || !pnpmVersionRegex.MatchString(ver) {
		return fmt.Errorf("invalid version %q", ver)
	}
	return nil
}

func validatePNPMSettings(settings PNPMSettings) error {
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

func (p *PNPMPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[PNPMItem, PNPMSettings](info)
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
func (p *PNPMPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (p *PNPMPlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *PNPMPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	if req.Command == sdk.CommandIsInstalled || req.Command == sdk.CommandList {
		req.Options.DryRun = false // reading changes nothing, so a dry run gives the real answer
	}
	if results, handled, err := runPNPMAsUser(ctx, req, emit); handled || err != nil {
		return results, err
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func (p *PNPMPlugin) resolveItems(items []PNPMItem) ([]resolvedPNPMItem, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	resolved := make([]resolvedPNPMItem, 0, len(items))
	for _, item := range items {
		r, err := item.resolve()
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, r)
	}
	return resolved, nil
}

// handleEnsureInstalled verifies pnpm is available (with no items) or installs
// only the requested packages that are not yet installed globally.
func (p *PNPMPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		if cc != nil && cc.Options.DryRun {
			return []sdk.Result{{Item: "pnpm", Status: sdk.StatusPlanned}}, nil
		}
		if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "pnpm", Status: sdk.StatusAlreadyInstalled}}, nil
	}

	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedResults(resolved, "install"), nil
	}
	if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
		return nil, err
	}

	matched, err := p.checkInstalled(ctx, settings, resolved)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, len(resolved))
	var missing []resolvedPNPMItem
	for i, item := range resolved {
		if matched[i] == "" {
			missing = append(missing, item)
			continue
		}
		results[i] = sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled, Version: matched[i]}
	}
	if len(missing) == 0 {
		return results, nil
	}
	if err := ensureWritableGlobalDir(settings); err != nil {
		return nil, err
	}
	added, err := p.add(ctx, settings, missing, sdk.StatusInstalled)
	if err != nil {
		return nil, err
	}
	for i, v := range matched {
		if v == "" {
			results[i], added = added[0], added[1:]
		}
	}
	return results, nil
}

// handleInstall installs global JavaScript packages via pnpm add -g.
func (p *PNPMPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedResults(resolved, "install"), nil
	}
	if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
		return nil, err
	}
	if err := ensureWritableGlobalDir(settings); err != nil {
		return nil, err
	}

	return p.add(ctx, settings, resolved, sdk.StatusInstalled)
}

// handleUninstall removes global JavaScript packages via pnpm remove -g.
func (p *PNPMPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedResults(resolved, "remove"), nil
	}
	if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
		return nil, err
	}
	if err := ensureWritableGlobalDir(settings); err != nil {
		return nil, err
	}

	pkgs := make([]string, 0, len(resolved))
	for _, item := range resolved {
		pkgs = append(pkgs, item.pkg)
	}
	args := buildPNPMArgs("remove", settings, false, pkgs...)
	if err := p.runPNPM(ctx, settings, args...); err != nil {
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
// version), or runs pnpm update -g when no items are specified.
func (p *PNPMPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}

	var resolved []resolvedPNPMItem
	if len(items) > 0 {
		var err error
		resolved, err = p.resolveItems(items)
		if err != nil {
			return nil, err
		}
	}

	if cc != nil && cc.Options.DryRun {
		if len(resolved) == 0 {
			return []sdk.Result{{Item: "pnpm", Status: sdk.StatusPlanned}}, nil
		}
		return plannedResults(resolved, "upgrade"), nil
	}
	if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
		return nil, err
	}
	if err := ensureWritableGlobalDir(settings); err != nil {
		return nil, err
	}

	if len(resolved) == 0 {
		args := buildPNPMArgs("update", settings, true)
		if err := p.runPNPM(ctx, settings, args...); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "pnpm", Status: sdk.StatusUpgraded}}, nil
	}

	return p.add(ctx, settings, resolved, sdk.StatusUpgraded)
}

// handleIsInstalled checks whether packages are installed globally using
// pnpm ls -g --json.
func (p *PNPMPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(items)
	if err != nil {
		return nil, err
	}
	if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
		return nil, err
	}

	matched, err := p.checkInstalled(ctx, settings, resolved)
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

// handleList prints globally installed pnpm packages.
func (p *PNPMPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}
	if err := p.ensurePNPMAvailable(ctx, settings); err != nil {
		return nil, err
	}

	installed, err := p.listInstalled(ctx, settings)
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
	return []sdk.Result{{Item: "pnpm", Status: sdk.StatusInstalled}}, nil
}

func (p *PNPMPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []PNPMItem, settings PNPMSettings) (sdk.Description, error) {
	if err := validatePNPMSettings(settings); err != nil {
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
				Target: "pnpm",
				Scope:  sdk.ScopeUser,
				Detail: "Verify pnpm is available",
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
				Detail: fmt.Sprintf("Ensure global pnpm package %s is installed", item.spec()),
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
				Detail: fmt.Sprintf("Install global pnpm package %s", item.spec()),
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
				Detail: fmt.Sprintf("Uninstall global pnpm package %s", item.pkg),
			})
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "pnpm",
				Scope:  sdk.ScopeUser,
				Detail: "Upgrade all global pnpm packages",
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
				Detail: fmt.Sprintf("Upgrade global pnpm package %s", item.spec()),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

type pnpmDepEntry struct {
	Version string `json:"version"`
}

type pnpmListProject struct {
	Dependencies         map[string]pnpmDepEntry `json:"dependencies"`
	DevDependencies      map[string]pnpmDepEntry `json:"devDependencies"`
	OptionalDependencies map[string]pnpmDepEntry `json:"optionalDependencies"`
}

func parsePNPMListJSON(raw []byte) (map[string]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]string{}, nil
	}
	installed := map[string]string{}
	collect := func(proj pnpmListProject) {
		// A dangling global link lists the name without a version.
		for _, deps := range []map[string]pnpmDepEntry{proj.Dependencies, proj.DevDependencies, proj.OptionalDependencies} {
			for name, dep := range deps {
				if _, ok := installed[name]; !ok && dep.Version != "" {
					installed[name] = dep.Version
				}
			}
		}
	}
	if trimmed[0] == '[' {
		var projects []pnpmListProject
		if err := json.Unmarshal(trimmed, &projects); err != nil {
			return nil, err
		}
		for _, proj := range projects {
			collect(proj)
		}
		return installed, nil
	}
	var project pnpmListProject
	if err := json.Unmarshal(trimmed, &project); err != nil {
		return nil, err
	}
	collect(project)
	return installed, nil
}

func (p *PNPMPlugin) listInstalled(ctx context.Context, settings PNPMSettings) (map[string]string, error) {
	args := buildPNPMArgs("ls", settings, false, "--json")
	stdout, stderr, runErr := p.runPNPMOutput(ctx, settings, args...)
	if runErr != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	installed, parseErr := parsePNPMListJSON(stdout)
	if parseErr == nil && (runErr == nil || len(installed) > 0) {
		return installed, nil
	}
	if runErr != nil {
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return nil, fmt.Errorf("pnpm ls -g failed: %w: %s", runErr, msg)
		}
		return nil, fmt.Errorf("pnpm ls -g failed: %w", runErr)
	}
	return nil, fmt.Errorf("failed to parse pnpm ls -g --json output: %w", parseErr)
}

// checkInstalled returns the matching installed version (or "" for a mismatch)
// for each item. Tag lookups are shared only within this request.
func (p *PNPMPlugin) checkInstalled(ctx context.Context, settings PNPMSettings, items []resolvedPNPMItem) ([]string, error) {
	installed, err := p.listInstalled(ctx, settings)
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
				want, err = p.resolveTag(ctx, settings, spec)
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

// viewArgs keeps pnpm in the project's directory for mise, but ignores the
// project's .npmrc (#1105). Through pnpm 10, npm handles view. It accepts -g
// but needs pnpm's global registry settings in its environment (#1437).
// Later versions reject -g and can read settings from another directory.
func (p *PNPMPlugin) viewArgs(ctx context.Context, settings PNPMSettings, args ...string) ([]string, []string, error) {
	v, err := p.detectVersion(ctx, settings)
	if err != nil {
		return nil, nil, err
	}
	view := []string{"view", "-C", outsideProjectDir()}
	var env []string
	if v != nil && v.Major() < 11 {
		view = []string{"view", "-g"}
		env, err = p.globalRegistryEnv(ctx, settings)
		if err != nil {
			return nil, nil, err
		}
	}
	view = append(view, args...)
	if reg := strings.TrimSpace(settings.Registry); reg != "" {
		view = append(view, "--registry", reg)
	}
	return view, env, nil
}

// Cache even an empty configuration or a failed probe, but never cancellation.
// The output can contain credentials, so keep it out of diagnostics.
func (p *PNPMPlugin) globalRegistryEnv(ctx context.Context, settings PNPMSettings) ([]string, error) {
	p.viewMu.Lock()
	defer p.viewMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.viewEnv != nil || p.viewEnvErr != nil {
		return p.viewEnv, p.viewEnvErr
	}
	stdout, _, err := p.runPNPMOutput(ctx, settings, "config", "list", "-g", "--json")
	var env []string
	if err != nil {
		err = errors.New("pnpm config list -g --json failed: run it to see the problem")
	} else {
		env, err = registryEnv(stdout)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.viewEnv, p.viewEnvErr = env, err
	return env, err
}

func registryEnv(raw []byte) ([]string, error) {
	var config map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&config) != nil || config == nil || len(bytes.TrimSpace(raw[decoder.InputOffset():])) != 0 {
		return nil, errors.New("pnpm config list -g --json returned invalid JSON: run it to see the problem")
	}
	env := make([]string, 0)
	for key, value := range config {
		switch key {
		case "registry", "cafile", "strict-ssl", "proxy", "https-proxy", "noproxy", "no-proxy":
		default:
			if !strings.HasSuffix(key, ":registry") && !strings.HasPrefix(key, "//") {
				continue
			}
		}
		if strings.ContainsAny(key, "=\x00") {
			continue
		}
		if !strings.HasPrefix(key, "//") && !strings.HasPrefix(key, "@") {
			key = strings.ReplaceAll(key, "-", "_")
		}
		switch value.(type) {
		case string, bool, json.Number:
			if value != "" {
				env = append(env, fmt.Sprintf("npm_config_%s=%v", key, value))
			}
		}
	}
	return env, nil
}

// redactCredentials hides the credentials in env, should npm quote one.
func redactCredentials(output []byte, env []string) []byte {
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		secret := strings.HasSuffix(key, ":_authToken") || strings.HasSuffix(key, ":_auth") || strings.HasSuffix(key, ":_password")
		if parsed, err := url.Parse(value); err == nil && parsed.User != nil {
			secret = true
		}
		if secret {
			output = bytes.ReplaceAll(output, []byte(value), []byte("***"))
		}
	}
	return output
}

// outsideProjectDir returns the filesystem root of the working directory.
func outsideProjectDir() string {
	wd, err := os.Getwd()
	if err != nil {
		wd = os.TempDir()
	}
	return filepath.VolumeName(wd) + string(filepath.Separator)
}

func (p *PNPMPlugin) resolveTag(ctx context.Context, settings PNPMSettings, spec string) (*semver.Version, error) {
	args, env, err := p.viewArgs(ctx, settings, spec, "version")
	if err != nil {
		return nil, err
	}
	stdout, stderr, err := runPNPMOutputWithEnv(ctx, settings, env, args...)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %s with pnpm view: check the tag, registry and network connection: %w", spec, commandError(err, redactCredentials(stdout, env), redactCredentials(stderr, env)))
	}
	v, err := semver.StrictNewVersion(strings.TrimSpace(string(stdout)))
	if err != nil {
		return nil, commandError(fmt.Errorf("cannot resolve %s: pnpm view returned an invalid version, check the tag and registry", spec), redactCredentials(stdout, env), nil)
	}
	return v, nil
}

// checkNodeEngines fails before pnpm adds a package whose engines.node
// excludes the node first on PATH, which runs the package's commands. pnpm
// only warns about a dependency's engines, and the package then fails when it
// runs (#984). Without a node on PATH, or with a version or range it cannot
// read, it lets pnpm go on.
func (p *PNPMPlugin) checkNodeEngines(ctx context.Context, settings PNPMSettings, items []resolvedPNPMItem) error {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		return nil //nolint:nilerr // without a node to compare, pnpm decides
	}
	cmd := sdk.NewCommandContext(ctx, nodePath, "--version")
	cmd.Env = buildPNPMEnv(settings)
	out, err := cmd.Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		return nil //nolint:nilerr // without a node version to compare, pnpm decides
	}
	node, err := semver.NewVersion(strings.TrimSpace(string(out)))
	if err != nil || node.Prerelease() != "" {
		// npm compares a prerelease node by rules Masterminds does not share.
		return nil //nolint:nilerr // without a node version to compare, pnpm decides
	}
	for _, item := range items {
		if !namesOneVersion(item.version) {
			continue
		}
		args, env, err := p.viewArgs(ctx, settings, item.spec(), "engines.node", "--json")
		if err != nil {
			// Leave configuration errors to pnpm add.
			return ctx.Err()
		}
		stdout, _, err := runPNPMOutputWithEnv(ctx, settings, env, args...)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			// pnpm add reports registry and network errors itself.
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
		return fmt.Errorf(
			"%s needs Node.js %s, but the node first on PATH (%s) is %s; put a Node.js that satisfies it first on PATH (for example activate mise, which manages the Node.js DevEx installs) or upgrade that Node.js, then retry",
			item.spec(), want, nodePath, node.Original(),
		)
	}
	return nil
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

// enginesNodeRange reads `pnpm view <spec> engines.node --json`: a string for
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

var firstAllowBuildVersion = semver.MustParse("10.4.0")

// Probe lazily on the first add. A cancelled probe must not cause a later
// request to skip reading the user's build policy.
func (p *PNPMPlugin) detectVersion(ctx context.Context, settings PNPMSettings) (*semver.Version, error) {
	p.versionMu.Lock()
	defer p.versionMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !p.versionChecked {
		stdout, _, err := p.runPNPMOutput(ctx, settings, "--version")
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err == nil {
			p.pnpmVersion, _ = semver.NewVersion(strings.TrimSpace(string(stdout)))
		}
		p.versionChecked = true
	}
	return p.pnpmVersion, nil
}

func (p *PNPMPlugin) add(ctx context.Context, settings PNPMSettings, items []resolvedPNPMItem, status sdk.ResultStatus) ([]sdk.Result, error) {
	if err := p.checkNodeEngines(ctx, settings, items); err != nil {
		return nil, err
	}
	v, err := p.detectVersion(ctx, settings)
	if err != nil {
		return nil, err
	}
	allow := v == nil || !v.LessThan(firstAllowBuildVersion)
	denied, withheld := map[string]bool{}, map[string]bool{}
	if allow && v != nil {
		if err := p.checkBuildPolicy(ctx, settings, v, items, denied, withheld); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, fmt.Errorf("cannot check pnpm build policy: %w", err)
		}
	}
	args := buildPNPMArgs("add", settings, true)
	if allow {
		for _, item := range items {
			if !denied[item.pkg] && !withheld[item.pkg] {
				args = append(args, "--allow-build="+item.pkg)
			}
		}
	}
	for _, item := range items {
		args = append(args, item.spec())
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stdout, stderr, err := p.runPNPMStreaming(ctx, settings, args...)
	if err != nil && allow && ctx.Err() == nil {
		for _, name := range deniedNames(string(stdout) + "\n" + string(stderr)) {
			denied[name] = true
		}
		retry := slices.DeleteFunc(args, func(arg string) bool {
			name, flag := strings.CutPrefix(arg, "--allow-build=")
			return flag && denied[name]
		})
		if len(retry) < len(args) {
			_, stderr, err = p.runPNPMStreaming(ctx, settings, retry...)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := finishPNPM("add", stderr, err); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		result := sdk.Result{
			Item:    item.id,
			Status:  status,
			Changes: []sdk.Change{{Kind: "package", Action: string(status), Name: item.spec()}},
		}
		warning := ""
		switch {
		case denied[item.pkg]:
			warning = fmt.Sprintf("%s: build scripts (postinstall) did not run because your pnpm configuration denies them", item.pkg)
		case withheld[item.pkg]:
			warning = fmt.Sprintf("%s: DevEx did not approve build scripts (postinstall) because your pnpm configuration denies some versions and %s may resolve to one; set an exact version, or approve with pnpm approve-builds -g", item.pkg, item.spec())
		}
		if warning != "" {
			p.logger.Warning("%s", warning)
			result.Data, _ = json.Marshal(map[string][]string{"warnings": {warning}})
		}
		results = append(results, result)
	}
	return results, nil
}

var ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

// pnpm 10.4.1+ reports all conflicting names together, usually on stdout.
func deniedNames(output string) []string {
	output = ansiCSI.ReplaceAllString(output, "")
	_, msg, ok := strings.Cut(output, "ERR_PNPM_OVERRIDING_IGNORED_BUILT_DEPENDENCIES")
	if !ok {
		return nil
	}
	_, list, ok := strings.Cut(msg, "current command: ")
	if !ok {
		return nil
	}
	line, _, _ := strings.Cut(list, "\n")
	return strings.Split(strings.TrimSpace(line), ", ")
}

// checkBuildPolicy marks the items whose build the user's pnpm configuration
// denies, so add never approves them with --allow-build (#980, #1098). It
// withholds approval when a tag or range may resolve to a denied version:
// pnpm resolves those with settings such as minimumReleaseAge. pnpm still
// skips a denied version's build, but an approval by name would stay recorded
// for every other version.
func (p *PNPMPlugin) checkBuildPolicy(ctx context.Context, settings PNPMSettings, v *semver.Version, items []resolvedPNPMItem, denied, withheld map[string]bool) error {
	policy := buildDenials{names: denied, versions: map[string][]*semver.Version{}}
	if err := p.readDeniedBuilds(ctx, settings, policy); err != nil {
		return err
	}
	// pnpm 12.22 and later keep global build decisions in config.yaml.
	if v.Major() >= 12 {
		if err := p.readGlobalPackagesConfig(ctx, settings, policy); err != nil {
			return err
		}
	}
	for _, item := range items {
		versions := policy.versions[item.pkg]
		if denied[item.pkg] || len(versions) == 0 {
			continue
		}
		got, err := semver.StrictNewVersion(strings.TrimPrefix(item.version, "v"))
		switch {
		case err != nil:
			withheld[item.pkg] = true
		case slices.ContainsFunc(versions, got.Equal):
			denied[item.pkg] = true
		}
	}
	return nil
}

// Global add can silently override workspace denials, even on releases that
// reject conflicts with package.json. Ask pnpm for the global project path
// so this also honors a global-dir configured outside DevEx.
func (p *PNPMPlugin) readDeniedBuilds(ctx context.Context, settings PNPMSettings, denied buildDenials) error {
	args := []string{"root", "-g"}
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		args = append(args, "--config.global-dir="+expandHomePath(dir))
	}
	stdout, stderr, err := p.runPNPMOutput(ctx, settings, args...)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err != nil {
		return fmt.Errorf("pnpm root -g: %w", commandError(err, stdout, stderr))
	}
	root := strings.TrimSpace(string(stdout))
	if !filepath.IsAbs(root) {
		return commandError(errors.New("pnpm root -g returned an invalid path"), stdout, stderr)
	}
	// In pnpm 10 root points at node_modules. In 11 it is the global project.
	if filepath.Base(root) == "node_modules" {
		root = filepath.Dir(root)
		var manifest struct {
			PNPM buildPolicy `json:"pnpm"`
		}
		raw, err := os.ReadFile(filepath.Join(root, "package.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if err := json.Unmarshal(raw, &manifest); err != nil {
				return err
			}
			manifest.PNPM.collectDenied(denied)
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, "pnpm-workspace.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var policy buildPolicy
	if err := yaml.Unmarshal(raw, &policy); err != nil {
		return err
	}
	policy.collectDenied(denied)
	return nil
}

// readGlobalPackagesConfig reads globalPackagesConfig from the global
// config.yaml, where pnpm approve-builds -g saves its decisions. Its errors
// leave out pnpm's output, which can quote other settings such as _auth.
func (p *PNPMPlugin) readGlobalPackagesConfig(ctx context.Context, settings PNPMSettings, denied buildDenials) error {
	stdout, _, err := p.runPNPMOutput(ctx, settings, "config", "get", "--global", "globalPackagesConfig", "--json")
	if err := ctx.Err(); err != nil {
		return err
	}
	if err != nil {
		return fmt.Errorf("pnpm config get --global globalPackagesConfig failed (%w): run it to see the problem", err)
	}
	raw := bytes.TrimSpace(stdout)
	if len(raw) == 0 || string(raw) == "undefined" {
		return nil
	}
	var policy *buildPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return errors.New("pnpm config get --global globalPackagesConfig returned invalid JSON: run it to see the problem")
	}
	if policy != nil {
		policy.collectDenied(denied)
	}
	return nil
}

// buildDenials holds the packages whose builds are denied for every version
// (names) and those denied only for some exact versions.
type buildDenials struct {
	names    map[string]bool
	versions map[string][]*semver.Version
}

type buildPolicy struct {
	Ignored     []string       `json:"ignoredBuiltDependencies" yaml:"ignoredBuiltDependencies"`
	AllowBuilds map[string]any `json:"allowBuilds" yaml:"allowBuilds"`
	Permissions map[string]any `json:"permissions" yaml:"permissions"`
}

func (policy buildPolicy) collectDenied(denied buildDenials) {
	for _, selector := range policy.Ignored {
		denied.add(selector)
	}
	for selector, allowed := range policy.AllowBuilds {
		if allowed == false {
			denied.add(selector)
		}
	}
	for selector, entry := range permissionRules(policy.Permissions) {
		if rule, ok := entry.(map[string]any); ok && rule["build"] == false {
			denied.add(selector)
		}
	}
}

// permissionRules accepts both forms of the pnpm 12 permissions setting: a map
// of selectors, or its grouped form with the selectors under rules.
func permissionRules(permissions map[string]any) map[string]any {
	rules, ok := permissions["rules"].(map[string]any)
	if !ok {
		return permissions
	}
	if _, isEntry := rules["build"].(bool); isEntry {
		return permissions
	}
	for key := range permissions {
		if key != "rules" && key != "unused" {
			return permissions
		}
	}
	return rules
}

// add records a selector: a bare name, or name@version with exact versions
// joined by ||, as pnpm accepts. Other forms, such as dependency paths, name
// no release that DevEx installs by name.
func (denied buildDenials) add(selector string) {
	at := strings.Index(selector, "@")
	if strings.HasPrefix(selector, "@") {
		at = strings.Index(selector[1:], "@")
		if at >= 0 {
			at++
		}
	}
	if at < 0 {
		denied.names[selector] = true
		return
	}
	name := selector[:at]
	var versions []*semver.Version
	for raw := range strings.SplitSeq(selector[at+1:], "||") {
		v, err := semver.StrictNewVersion(strings.TrimPrefix(strings.TrimSpace(raw), "v"))
		if err != nil {
			return
		}
		versions = append(versions, v)
	}
	denied.versions[name] = append(denied.versions[name], versions...)
}

func buildPNPMArgs(subcommand string, settings PNPMSettings, includeRegistry bool, extra ...string) []string {
	args := []string{subcommand, "-g"}
	if includeRegistry {
		if reg := strings.TrimSpace(settings.Registry); reg != "" {
			args = append(args, "--registry", reg)
		}
	}
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		args = append(args, "--global-dir", expandHomePath(dir))
	}
	args = append(args, extra...)
	return args
}

func defaultPNPMHome() string {
	if env := strings.TrimSpace(os.Getenv("PNPM_HOME")); env != "" {
		return env
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "pnpm")
	}
	if runtime.GOOS == "windows" {
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			return filepath.Join(local, "pnpm")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "AppData", "Local", "pnpm")
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "pnpm")
	}
	return filepath.Join(home, ".local", "share", "pnpm")
}

func (p *PNPMPlugin) ensurePNPMAvailable(ctx context.Context, settings PNPMSettings) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	original := os.Getenv("PATH")
	defer func() {
		if err != nil {
			_ = os.Setenv("PATH", original)
		}
	}()
	var candidates []string
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		expanded := expandHomePath(dir)
		candidates = append(candidates, filepath.Join(expanded, "bin"), expanded)
	}
	if home := defaultPNPMHome(); home != "" {
		candidates = append(candidates, filepath.Join(home, "bin"), home)
	}
	if _, err := exec.LookPath("pnpm"); err == nil {
		if err := skipBrokenMiseShim(ctx, "pnpm", settings, candidates); err != nil {
			return err
		}
		return ensureNodeOnPath(ctx, settings)
	}
	for _, dir := range candidates {
		if hasExecutable(dir, "pnpm") && !isMiseShimDir(dir) {
			prependToProcessPath([]string{dir})
			if _, err := exec.LookPath("pnpm"); err == nil {
				return ensureNodeOnPath(ctx, settings)
			}
		}
	}
	return fmt.Errorf("pnpm is not available on this system; install pnpm first (for example: devex install pnpm)")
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

// ensureNodeOnPath adds mise's shims when node is not on PATH yet, as right
// after DevEx installed Node.js with mise in the same run: package lifecycle
// scripts (Junie's postinstall, for example) run node. It appends the shims
// so a mise pnpm shim there never replaces the pnpm already found.
func ensureNodeOnPath(ctx context.Context, settings PNPMSettings) error {
	if _, err := exec.LookPath("node"); err == nil {
		return skipBrokenMiseShim(ctx, "node", settings, nil)
	}
	home, _ := os.UserHomeDir()
	dirs := miseShimDirs(runtime.GOOS, os.Getenv, home)
	for _, dir := range dirs {
		if hasExecutable(dir, "node") {
			appendToProcessPath(dir)
			return skipBrokenMiseShim(ctx, "node", settings, nil)
		}
	}
	return nil
}

func appendToProcessPath(dir string) {
	if current := os.Getenv("PATH"); current != "" {
		_ = os.Setenv("PATH", current+string(os.PathListSeparator)+dir)
	} else {
		_ = os.Setenv("PATH", dir)
	}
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

func hasExecutable(dir, name string) bool {
	candidates := []string{filepath.Join(dir, name)}
	if runtime.GOOS == "windows" {
		candidates = append(candidates,
			filepath.Join(dir, name+".exe"),
			filepath.Join(dir, name+".cmd"),
			filepath.Join(dir, name+".bat"),
		)
	}
	for _, path := range candidates {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0 {
			return true
		}
	}
	return false
}

func ensureWritableGlobalDir(settings PNPMSettings) error {
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		target := expandHomePath(dir)
		if !isPathWritable(target) {
			return fmt.Errorf(
				"pnpm global_dir %q is not writable. Choose a user-writable path for plugins.package-manager-pnpm.global_dir",
				target,
			)
		}
	}
	return nil
}

func isPathWritable(target string) bool {
	dir := filepath.Clean(target)
	for {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return false
			}
			f, createErr := os.CreateTemp(dir, ".devex-pnpm-write-check-*")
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

func (p *PNPMPlugin) runPNPM(ctx context.Context, settings PNPMSettings, args ...string) error {
	cmd := sdk.NewCommandContext(ctx, "pnpm", args...)
	cmd.Env = buildPNPMEnv(settings)
	var stderr bytes.Buffer
	cmd.Stdout = os.Stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return finishPNPM(args[0], stderr.Bytes(), err)
}

func finishPNPM(command string, stderr []byte, err error) error {
	if len(stderr) > 0 {
		_, _ = os.Stderr.Write(stderr)
	}
	if err != nil {
		errText := string(stderr)
		if isPermissionError(errText) {
			return fmt.Errorf(
				"pnpm %s failed with permission denied. Set plugins.package-manager-pnpm.global_dir to a user-writable directory: %s",
				command,
				strings.TrimSpace(errText),
			)
		}
		if msg := strings.TrimSpace(errText); msg != "" {
			return fmt.Errorf("pnpm %s failed: %w: %s", command, err, msg)
		}
		return fmt.Errorf("pnpm %s failed: %w", command, err)
	}
	return nil
}

func (p *PNPMPlugin) runPNPMOutput(ctx context.Context, settings PNPMSettings, args ...string) ([]byte, []byte, error) {
	return runPNPMOutputWithEnv(ctx, settings, nil, args...)
}

func runPNPMOutputWithEnv(ctx context.Context, settings PNPMSettings, env []string, args ...string) ([]byte, []byte, error) {
	cmd := sdk.NewCommandContext(ctx, "pnpm", args...)
	cmd.Env = mergeEnv(buildPNPMEnv(settings), env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// runPNPMStreaming shows pnpm's stdout as it runs, as runPNPM does, and also
// returns it so callers can read pnpm's error codes.
func (p *PNPMPlugin) runPNPMStreaming(ctx context.Context, settings PNPMSettings, args ...string) ([]byte, []byte, error) {
	cmd := sdk.NewCommandContext(ctx, "pnpm", args...)
	cmd.Env = buildPNPMEnv(settings)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = io.MultiWriter(os.Stdout, &stdout)
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func buildPNPMEnv(settings PNPMSettings) []string {
	// Global commands ignore the project's packageManager pin. Keep the
	// version probe and view on that same binary, including pnpm 11.
	overrides := []string{
		"npm_config_manage_package_manager_versions=false",
		"pnpm_config_pm_on_fail=ignore",
		// pnpm 9 and 10 refuse --version in a project pinned to yarn or npm.
		"npm_config_package_manager_strict=false",
	}
	home := strings.TrimSpace(os.Getenv("PNPM_HOME"))
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		home = expandHomePath(dir)
		overrides = append(overrides, "PNPM_HOME="+home)
	} else if home == "" {
		if home = defaultPNPMHome(); home != "" {
			overrides = append(overrides, "PNPM_HOME="+home)
		}
	}
	if home != "" {
		// pnpm refuses global installs (ERR_PNPM_GLOBAL_BIN_DIR_NOT_IN_PATH)
		// unless its global bin directory is on PATH: $PNPM_HOME/bin from
		// pnpm 11, $PNPM_HOME itself in pnpm 10.
		sep := string(os.PathListSeparator)
		overrides = append(overrides, "PATH="+filepath.Join(home, "bin")+sep+home+sep+os.Getenv("PATH"))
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

func plannedResults(items []resolvedPNPMItem, action string) []sdk.Result {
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
