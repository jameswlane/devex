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

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const pluginName = "package-manager-pnpm"

// PNPMItem is the per-item payload accepted by the pnpm provider.
type PNPMItem struct {
	sdk.ItemBase
	Package string `json:"package" devex:"required,description=npm package name to install globally"`
	Version string `json:"version,omitempty" devex:"description=Package version or dist-tag (default latest)"`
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
		if err := p.ensurePNPMAvailable(settings); err != nil {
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
	if err := p.ensurePNPMAvailable(settings); err != nil {
		return nil, err
	}

	installed, err := p.listInstalled(ctx, settings)
	if err != nil {
		return nil, err
	}

	var missingSpecs []string
	itemMissing := make([]bool, len(resolved))
	for i, item := range resolved {
		if !isPackageSatisfied(installed, item.pkg, item.version) {
			missingSpecs = append(missingSpecs, item.spec())
			itemMissing[i] = true
		}
	}

	if len(missingSpecs) > 0 {
		if err := ensureWritableGlobalDir(settings); err != nil {
			return nil, err
		}
		args := buildPNPMArgs("add", settings, true, missingSpecs...)
		if err := p.runPNPM(ctx, settings, args...); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(resolved))
	for i, item := range resolved {
		if !itemMissing[i] {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusAlreadyInstalled,
				Version: installed[item.pkg],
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
	if err := p.ensurePNPMAvailable(settings); err != nil {
		return nil, err
	}
	if err := ensureWritableGlobalDir(settings); err != nil {
		return nil, err
	}

	specs := make([]string, 0, len(resolved))
	for _, item := range resolved {
		specs = append(specs, item.spec())
	}
	args := buildPNPMArgs("add", settings, true, specs...)
	if err := p.runPNPM(ctx, settings, args...); err != nil {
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
	if err := p.ensurePNPMAvailable(settings); err != nil {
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
	if err := p.ensurePNPMAvailable(settings); err != nil {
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

	specs := make([]string, 0, len(resolved))
	for _, item := range resolved {
		specs = append(specs, item.spec())
	}
	args := buildPNPMArgs("add", settings, true, specs...)
	if err := p.runPNPM(ctx, settings, args...); err != nil {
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
	if err := p.ensurePNPMAvailable(settings); err != nil {
		return nil, err
	}

	installed, err := p.listInstalled(ctx, settings)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		if isPackageSatisfied(installed, item.pkg, item.version) {
			results = append(results, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusInstalled,
				Version: installed[item.pkg],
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
func (p *PNPMPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, _ []PNPMItem, settings PNPMSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePNPMSettings(settings); err != nil {
		return nil, err
	}
	if err := p.ensurePNPMAvailable(settings); err != nil {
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

func isPackageSatisfied(installed map[string]string, pkg, version string) bool {
	got, ok := installed[pkg]
	if !ok {
		return false
	}
	if !exactVersionRegex.MatchString(version) {
		// A range or dist-tag was resolved by the package manager at install
		// time; whatever it installed satisfies it.
		return true
	}
	return got == strings.TrimPrefix(version, "v")
}

var exactVersionRegex = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.+-]+)?$`)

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
	if subcommand == "add" {
		// pnpm skips dependency build scripts unless approved. The user asked
		// for these packages, so their own postinstall scripts (Junie's
		// launcher, for example) run as they would under npm.
		for _, spec := range extra {
			name, _ := splitPackageSpec(spec, "")
			args = append(args, "--allow-build="+name)
		}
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

func (p *PNPMPlugin) ensurePNPMAvailable(settings PNPMSettings) error {
	if _, err := exec.LookPath("pnpm"); err == nil {
		ensureNodeOnPath()
		return nil
	}
	var candidates []string
	if dir := strings.TrimSpace(settings.GlobalDir); dir != "" {
		expanded := expandHomePath(dir)
		candidates = append(candidates, filepath.Join(expanded, "bin"), expanded)
	}
	if home := defaultPNPMHome(); home != "" {
		candidates = append(candidates, filepath.Join(home, "bin"), home)
	}
	for _, dir := range candidates {
		if hasExecutable(dir, "pnpm") {
			prependToProcessPath([]string{dir})
			if _, err := exec.LookPath("pnpm"); err == nil {
				ensureNodeOnPath()
				return nil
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
func ensureNodeOnPath() {
	if _, err := exec.LookPath("node"); err == nil {
		return
	}
	home, _ := os.UserHomeDir()
	dirs := miseShimDirs(runtime.GOOS, os.Getenv, home)
	for _, dir := range dirs {
		if hasExecutable(dir, "node") {
			appendToProcessPath(dir)
			return
		}
	}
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
				"pnpm global_dir %q is not writable without root privileges; DevEx never runs pnpm under sudo. Choose a user-writable path for plugins.package-manager-pnpm.global_dir",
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
	if stderr.Len() > 0 {
		_, _ = os.Stderr.Write(stderr.Bytes())
	}
	if err != nil {
		errText := stderr.String()
		if isPermissionError(errText) {
			return fmt.Errorf(
				"pnpm %s failed with permission denied; DevEx never runs pnpm under sudo. Set plugins.package-manager-pnpm.global_dir to a user-writable directory: %s",
				args[0],
				strings.TrimSpace(errText),
			)
		}
		if msg := strings.TrimSpace(errText); msg != "" {
			return fmt.Errorf("pnpm %s failed: %w: %s", args[0], err, msg)
		}
		return fmt.Errorf("pnpm %s failed: %w", args[0], err)
	}
	return nil
}

func (p *PNPMPlugin) runPNPMOutput(ctx context.Context, settings PNPMSettings, args ...string) ([]byte, []byte, error) {
	cmd := sdk.NewCommandContext(ctx, "pnpm", args...)
	cmd.Env = buildPNPMEnv(settings)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func buildPNPMEnv(settings PNPMSettings) []string {
	var overrides []string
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
