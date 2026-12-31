// Package main implements the APT package manager plugin for the DevEx CLI.
// This plugin provides Debian/Ubuntu package management with deb822 repository
// management, pinned GPG keyrings, ownership tracking, debconf preseeding, and
// batched package transactions over plugin protocol v2.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// APTVersion represents APT version information.
type APTVersion struct {
	Major int
	Minor int
	Patch int
}

// APTItem is the per-item payload accepted by the APT plugin.
type APTItem struct {
	sdk.PackagesItem
	Sources []APTSource `json:"sources,omitempty" devex:"description=Third-party APT sources required by this item"`
	Debconf []string    `json:"debconf,omitempty" devex:"description=Debconf preseed lines applied before package installation"`
	Query   string      `json:"query,omitempty" devex:"description=Search query string"`
}

func (i APTItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i APTItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	if len(i.Sources) > 0 && i.Sources[0].Name != "" {
		return i.Sources[0].Name
	}
	return i.Query
}

// APTSettings holds provider-wide settings for APT commands.
type APTSettings struct {
	sdk.SettingsBase
	Yes         bool        `json:"yes,omitempty" devex:"description=Automatically answer yes to prompts"`
	Update      bool        `json:"update,omitempty" devex:"description=Force package list refresh before installing"`
	SkipUpdate  bool        `json:"skip_update,omitempty" devex:"description=Skip updating package lists"`
	FixBroken   bool        `json:"fix_broken,omitempty" devex:"description=Attempt to fix broken dependencies"`
	Purge       bool        `json:"purge,omitempty" devex:"description=Remove packages and their configuration files"`
	Autoremove  bool        `json:"autoremove,omitempty" devex:"description=Remove automatically installed dependencies"`
	Installed   bool        `json:"installed,omitempty" devex:"description=List only installed packages"`
	Upgradable  bool        `json:"upgradable,omitempty" devex:"description=List only upgradable packages"`
	Manual      bool        `json:"manual,omitempty" devex:"description=List manually installed packages"`
	Query       string      `json:"query,omitempty" devex:"description=Search query string"`
	Sources     []APTSource `json:"sources,omitempty" devex:"description=Extra APT sources configured on every install or add-repository call"`
	ListsMaxAge string      `json:"lists_max_age,omitempty" devex:"description=Reuse populated APT lists younger than this duration (default 15m; 0 always refreshes)"`
	GetOptions  []string    `json:"get_options,omitempty" devex:"description=Extra allowlisted apt-get -o Key=Value options"`
	FixIssues   bool        `json:"fix_issues,omitempty" devex:"description=Attempt to fix repository issues"`
	Verbose     bool        `json:"verbose,omitempty" devex:"description=Enable verbose output"`
}

// APTInstaller implements APT package manager functionality as a protocol v2 plugin.
type APTInstaller struct {
	*sdk.PackageManagerPlugin
	provider      *sdk.Provider[APTItem, APTSettings]
	logger        sdk.Logger
	aptVersion    *APTVersion
	versionCached bool

	// Overridable filesystem, clock, and HTTP hooks for isolated testing.
	aptEtcDir     string
	listsDir      string
	ownershipPath string
	osReleasePath string
	httpClient    *http.Client
	nowFn         func() time.Time
}

// SetAPTEtcDir overrides the /etc/apt root directory (for testing).
func (a *APTInstaller) SetAPTEtcDir(dir string) { a.aptEtcDir = dir }

// SetListsDir overrides the /var/lib/apt/lists directory (for testing).
func (a *APTInstaller) SetListsDir(dir string) { a.listsDir = dir }

// SetOwnershipPath overrides the ownership state file path (for testing).
func (a *APTInstaller) SetOwnershipPath(path string) { a.ownershipPath = path }

// SetOSReleasePath overrides the /etc/os-release path used to resolve {codename} (for testing).
func (a *APTInstaller) SetOSReleasePath(path string) { a.osReleasePath = path }

// SetHTTPClient overrides the HTTP client used to download GPG keys (for testing).
func (a *APTInstaller) SetHTTPClient(client *http.Client) { a.httpClient = client }

// SetNow overrides the clock used for list freshness and slow-mirror warnings (for testing).
func (a *APTInstaller) SetNow(fn func() time.Time) { a.nowFn = fn }

func (a *APTInstaller) now() time.Time {
	if a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

func (a *APTInstaller) listsPath() string {
	if strings.TrimSpace(a.listsDir) != "" {
		return a.listsDir
	}
	return "/var/lib/apt/lists"
}

func (a *APTInstaller) initProvider(info sdk.PluginInfo) {
	info.Commands = append(info.Commands, sdk.PluginCommand{Name: sdk.CommandAutoremove, Privilege: &sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Description: "Remove orphaned packages"})
	p := sdk.NewProvider[APTItem, APTSettings](info)
	p.Handle(sdk.CommandEnsureInstalled, a.handleEnsureInstalled)
	p.Handle(sdk.CommandAutoremove, handleAutoremove)
	p.Handle(sdk.CommandInstall, a.handleInstall)
	p.Handle(sdk.CommandUninstall, a.handleUninstall)
	p.Handle(sdk.CommandIsInstalled, a.handleIsInstalled)
	p.HandlePackageQuery(sdk.CommandRepositoryStatus, "Check package origin and repository status", byName(repositoryStatus))
	p.HandlePackageQuery(sdk.CommandSecurityUpdates, "Check for security updates", byName(securityUpdates))
	p.HandlePackageQuery(sdk.CommandPackageInfo, "Read installed package information", byName(packageInfo))
	p.HandlePackageQuery(sdk.CommandDependents, "List installed reverse dependencies", byName(getAptDependents))

	p.Handle(sdk.CommandUpgrade, a.handleUpgrade)
	p.Handle(sdk.CommandList, a.handleList)
	p.Handle("update", a.handleUpdate)
	p.Handle("search", a.handleSearch)
	p.Handle("info", a.handleInfo)
	p.Handle("add-repository", a.handleAddRepository)
	p.Handle("remove-repository", a.handleRemoveRepository)
	p.Handle("validate-repository", a.handleValidateRepository)
	p.HandleDescribe(a.handleDescribe)
	a.provider = p
}

// Info returns the plugin's protocol v2 manifest.
func (a *APTInstaller) Info() sdk.PluginInfo {
	if a.provider != nil {
		return a.provider.Info()
	}
	return a.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (a *APTInstaller) Schema() map[string]any {
	if a.provider == nil {
		a.initProvider(a.PackageManagerPlugin.Info())
	}
	return a.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (a *APTInstaller) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if a.provider == nil {
		a.initProvider(a.PackageManagerPlugin.Info())
	}
	return a.provider.ExecuteRequest(ctx, req, emit)
}

// SetLogger sets the logger for the APT installer.
func (a *APTInstaller) SetLogger(logger sdk.Logger) {
	a.logger = logger
}

func (a *APTInstaller) getLogger() sdk.Logger {
	if a.logger != nil {
		return a.logger
	}
	return sdk.NewDefaultLogger(true)
}

func (a *APTInstaller) checkAvailable() error {
	if !a.IsAvailable() {
		return fmt.Errorf("apt is not available on this system")
	}
	return nil
}

// GetAPTVersion detects the APT version with caching.
func (a *APTInstaller) GetAPTVersion() (*APTVersion, error) {
	if a.versionCached && a.aptVersion != nil {
		return a.aptVersion, nil
	}

	output, err := a.ExecManagerCommandOutput("search", "--version")
	if err != nil {
		output, err = sdk.ExecCommandOutputWithTimeoutAndOperation(a.GetTimeout("search"), "search", "apt-get", "--version")
		if err != nil {
			return nil, fmt.Errorf("failed to detect APT version: %w", err)
		}
	}

	versionRegex := regexp.MustCompile(`apt\s+(\d+)\.(\d+)\.(\d+)`)
	matches := versionRegex.FindStringSubmatch(output)
	if len(matches) < 4 {
		versionRegex = regexp.MustCompile(`apt\s+(\d+)\.(\d+)`)
		matches = versionRegex.FindStringSubmatch(output)
		if len(matches) < 3 {
			return nil, fmt.Errorf("failed to parse APT version from output: %s", output)
		}
		matches = append(matches, "0")
	}

	major, _ := strconv.Atoi(matches[1])
	minor, _ := strconv.Atoi(matches[2])
	patch, _ := strconv.Atoi(matches[3])

	a.aptVersion = &APTVersion{
		Major: major,
		Minor: minor,
		Patch: patch,
	}
	a.versionCached = true

	a.getLogger().Debug("Detected APT version", "version", fmt.Sprintf("%d.%d.%d", major, minor, patch))
	return a.aptVersion, nil
}

// GetAPTCommand returns the appropriate APT command based on version.
func (a *APTInstaller) GetAPTCommand() string {
	if version, err := a.GetAPTVersion(); err == nil && version.Major < 1 {
		return "apt-get"
	}
	return "apt"
}

func (a *APTInstaller) isPackageInstalled(packageName string) (bool, error) {
	installed, _, err := a.packageState(packageName)
	return installed, err
}

func (a *APTInstaller) packageState(packageName string) (bool, string, error) {
	installed, version, _, err := a.queryPackageState(packageName)
	return installed, version, err
}

// queryPackageState looks up the bare name and, for a name=version request,
// compares the installed version the way apt-get install does: exactly. A
// successful query with no matching installed record still describes existing
// dpkg state. Only exit 1 establishes absence for automatic compensation.
func (a *APTInstaller) queryPackageState(packageName string) (installed bool, version string, residual bool, err error) {
	if err := a.validatePackageName(packageName); err != nil {
		return false, "", false, err
	}

	name, wanted := splitRequest(packageName)
	output, err := sdk.ExecCommandOutputWithTimeoutAndOperation(a.GetTimeout("search"), "search", "dpkg-query", "-W", "-f=${Status}\t${Version}\n", name)
	if err != nil {
		if dpkgPackageAbsent(err) {
			return false, "", false, nil
		}
		return false, "", false, fmt.Errorf("dpkg-query failed for %s: %w", packageName, err)
	}

	for _, line := range strings.Split(output, "\n") {
		status, v, _ := strings.Cut(line, "\t")
		v = strings.TrimSpace(v)
		fields := strings.Fields(status)
		if len(fields) == 3 && fields[1] == "ok" && fields[2] == "installed" && (wanted == "" || v == wanted) {
			return true, v, false, nil
		}
	}
	return false, "", true, nil
}

// queryInstalledPackages probes all packages in one dpkg-query invocation.
// dpkg-query exits 1 when some packages are absent while still printing the
// known ones, so output is parsed on exit 0 or 1.
func (a *APTInstaller) queryInstalledPackages(packages []string) map[string]bool {
	installed := make(map[string]bool, len(packages))
	if len(packages) == 0 {
		return installed
	}
	args := []string{"-W", "-f=${Package}\t${Status}\n"}
	for _, pkg := range packages {
		if _, version := splitRequest(pkg); version != "" {
			// A failed query leaves the package to apt-get, like the one below.
			installed[pkg], _ = a.isPackageInstalled(pkg)
			continue
		}
		args = append(args, pkg)
	}
	if len(args) == 2 {
		return installed
	}
	output, err := sdk.ExecCommandOutputWithTimeoutAndOperation(a.GetTimeout("search"), "search", "dpkg-query", args...)
	if err != nil && !dpkgPackageAbsent(err) {
		return installed
	}
	for _, line := range strings.Split(output, "\n") {
		name, status, found := strings.Cut(line, "\t")
		fields := strings.Fields(status)
		if found && len(fields) == 3 && fields[1] == "ok" && fields[2] == "installed" {
			installed[strings.TrimSpace(name)] = true
		}
	}
	return installed
}

func (a *APTInstaller) versionedResult(item APTItem, status sdk.ResultStatus, action string) sdk.Result {
	changes := packageChanges(item.effectivePackages(), action)
	for i := range changes {
		if installed, version, err := a.packageState(changes[i].Name); err == nil && installed {
			changes[i].Version = version
		}
	}
	result := sdk.Result{Item: item.itemID(), Status: status, Changes: changes}
	if len(changes) == 1 {
		result.Version = changes[0].Version
	}
	return result
}

func dpkgPackageAbsent(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

func (a *APTInstaller) collectValidatedPackages(items []APTItem) ([]string, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	seen := make(map[string]bool)
	var packages []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			if err := a.validatePackageName(""); err != nil {
				return nil, fmt.Errorf("invalid package name '': %w", err)
			}
		}
		for _, pkg := range pkgs {
			if err := a.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name '%s': %w", pkg, err)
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

// populatedAptLists reports whether path holds at least one downloaded *_Packages index.
func populatedAptLists(path string) bool {
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.Contains(entry.Name(), "_Packages") {
			return true
		}
	}
	return false
}

// aptMirrorWarning gives actionable guidance when apt-get update takes longer than 20s.
func aptMirrorWarning(elapsed time.Duration) string {
	if elapsed <= 20*time.Second {
		return ""
	}
	return fmt.Sprintf("apt-get update took %s. Check for a slow mirror or IPv4/IPv6 connectivity delays; try apt-get -o Acquire::ForceIPv4=true update or choose a closer mirror.", elapsed.Round(time.Second))
}

// ensureListsFresh runs apt-get update once when lists are stale, unpopulated,
// sources changed, any DevEx-configured source is missing its release index, or
// settings.Update is true. Safety rule: skip_update is ignored when this call
// itself created or updated a source, keyring, or pin file, or when a
// DevEx-configured source has no release index yet, so packages never install
// from lists that predate their source. Returns one of "skipped", "fresh",
// "refreshed", or "failed".
func (a *APTInstaller) ensureListsFresh(ctx context.Context, cc *sdk.CommandContext, settings APTSettings, getOpts []string, maxAge time.Duration, sourcesChanged bool, configuredSources []APTSource) (string, error) {
	if cc.Options.Offline {
		return "skipped", nil
	}
	path := a.listsPath()
	missingIndex := false
	for _, src := range configuredSources {
		if a.verifySourceIndexes(ctx, src) != nil {
			missingIndex = true
			break
		}
	}
	if settings.SkipUpdate && !sourcesChanged && !missingIndex {
		return "skipped", nil
	}
	fresh := false
	if !settings.Update && !sourcesChanged && !missingIndex && maxAge > 0 {
		if info, err := os.Stat(path); err == nil {
			age := a.now().Sub(info.ModTime())
			fresh = age >= 0 && age < maxAge && populatedAptLists(path)
		}
	}
	if fresh {
		cc.Progress("", "Package lists are fresh; skipping apt-get update", 25)
		a.getLogger().Println("Package lists are fresh; skipping apt-get update")
		return "fresh", nil
	}
	cc.Progress("", "Updating package lists...", 20)
	a.getLogger().Println("Updating package lists...")
	start := a.now()
	args := append(append([]string{}, getOpts...), "update")
	err := a.execMutation(ctx, cc, "update", args...)
	if warning := aptMirrorWarning(a.now().Sub(start)); warning != "" {
		a.getLogger().Warning("%s", warning)
		cc.Progress("", "Warning: "+warning, 30)
	}
	if err != nil {
		return "failed", fmt.Errorf("failed to update package lists: %w", err)
	}
	return "refreshed", nil
}

func (a *APTInstaller) applyDebconf(ctx context.Context, cc *sdk.CommandContext, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	payload := strings.Join(lines, "\n") + "\n"
	opCtx, cancel := context.WithTimeout(ctx, a.GetTimeout("install"))
	defer cancel()
	return sdk.RunOperation(
		opCtx,
		sdk.ExecutionRequest{
			Privilege:  sdk.OperationPrivilege{Scope: sdk.ScopeSystem},
			Name:       "debconf-set-selections",
			Unattended: a.isUnattended(cc),
		},
		sdk.OperationIO{
			Stdin:  strings.NewReader(payload),
			Stdout: os.Stdout,
			Stderr: os.Stderr,
		},
	)
}

var aptMissingPackageRe = regexp.MustCompile(`(?m)^E: (Unable to locate package .+|Package .+ has no installation candidate|(?:Version|Release) .+ was not found)$`)

// Only a definite package lookup failure is useful before a channel switch.
// APT may be absent, or unable to simulate a transaction until lists refresh.
func checkPackageAvailability(ctx context.Context, packages []string) error {
	args := append([]string{"--simulate", "install", "--"}, packages...)
	cmd := sdk.NewCommandContext(ctx, "apt-get", args...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	if missing := aptMissingPackageRe.FindSubmatch(output); missing != nil {
		return fmt.Errorf("%s. If the package lists are out of date, run sudo apt-get update", missing[1])
	}
	return nil
}

func (a *APTInstaller) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := a.collectValidatedPackages(items)
	if err != nil {
		return nil, err
	}
	getOpts, err := validateGetOptions(settings.GetOptions)
	if err != nil {
		return nil, err
	}
	maxAge, err := parseListsMaxAge(settings.ListsMaxAge)
	if err != nil {
		return nil, err
	}
	defaultArch := defaultHostArch(cc)
	settingsSources, err := a.validateAndDedupeSources(settings.Sources, defaultArch)
	if err != nil {
		return nil, fmt.Errorf("invalid settings source: %w", err)
	}
	itemSourceErr := make([]error, len(items))
	itemSources := make([][]APTSource, len(items))
	for i, item := range items {
		deduped, srcErr := a.validateAndDedupeSources(item.Sources, defaultArch)
		if srcErr != nil {
			itemSourceErr[i] = fmt.Errorf("invalid source for %s: %w", item.itemID(), srcErr)
			continue
		}
		itemSources[i] = deduped
		for _, line := range item.Debconf {
			if err := validateDebconfLine(line); err != nil {
				itemSourceErr[i] = fmt.Errorf("invalid debconf preseed for %s: %w", item.itemID(), err)
				break
			}
		}
	}

	if cc.Options.DryRun {
		// Pre-install hooks can add a repository that isn't visible yet.
		checkLists := cc.Request.Command == sdk.CommandInstall && len(settingsSources) == 0 &&
			os.Getenv("DEVEX_PRE_INSTALL_HOOKS") != "1" && populatedAptLists(a.listsPath())
		results := make([]sdk.Result, 0, len(items))
		for i, item := range items {
			if checkLists && itemSourceErr[i] == nil && len(itemSources[i]) == 0 {
				itemSourceErr[i] = checkPackageAvailability(ctx, item.effectivePackages())
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if itemSourceErr[i] != nil {
				results = append(results, sdk.Result{
					Item:   item.itemID(),
					Status: sdk.StatusFailed,
					Error:  itemSourceErr[i].Error(),
				})
				continue
			}
			changes := a.plannedSourceChanges(itemSources[i], "create")
			changes = append(changes, packageChanges(item.effectivePackages(), "install")...)
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: changes,
			})
		}
		return results, nil
	}

	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	// Step (a): apply settings sources and every valid item's sources + keys + pins.
	hasAnySources := len(settingsSources) > 0
	for i := range items {
		if itemSourceErr[i] == nil && len(itemSources[i]) > 0 {
			hasAnySources = true
			break
		}
	}
	sourcesChanged := false
	itemSourceChanges := make([][]sdk.Change, len(items))
	var configuredSettingsSources []APTSource
	configuredItemSources := make([][]APTSource, len(items))
	if hasAnySources {
		unlock, lockErr := a.lockOwnership()
		if lockErr != nil {
			return nil, lockErr
		}
		st, loadErr := a.loadOwnership()
		if loadErr != nil {
			unlock()
			return nil, loadErr
		}
		itemDupErrs, settingsDupErr := a.checkDuplicateDevExSources(settingsSources, itemSources, itemSourceErr, st)
		if settingsDupErr != nil {
			unlock()
			return nil, settingsDupErr
		}
		for i, dupErr := range itemDupErrs {
			if dupErr != nil && itemSourceErr[i] == nil {
				itemSourceErr[i] = dupErr
			}
		}
		groups := [][]APTSource{settingsSources}
		for i := range items {
			if itemSourceErr[i] == nil {
				groups = append(groups, itemSources[i])
			}
		}
		if err := a.checkCARoots(st, cc.Options.Offline, groups...); err != nil {
			unlock()
			return nil, err
		}

		stateDirty := false
		for _, src := range settingsSources {
			_, mod, configured, dirty, applyErr := a.applySource(ctx, cc, settingsSourceOwner, src, st)
			if dirty {
				stateDirty = true
			}
			if mod {
				sourcesChanged = true
			}
			if configured {
				configuredSettingsSources = append(configuredSettingsSources, src)
			}
			if applyErr != nil {
				if stateDirty {
					_ = a.saveOwnership(st)
				}
				unlock()
				return nil, fmt.Errorf("apply settings source %s: %w", src.Name, applyErr)
			}
		}

		for i, item := range items {
			if itemSourceErr[i] != nil {
				continue
			}
			id := item.itemID()
			for _, src := range itemSources[i] {
				ch, mod, configured, dirty, applyErr := a.applySource(ctx, cc, id, src, st)
				if dirty {
					stateDirty = true
				}
				if mod {
					sourcesChanged = true
				}
				if configured {
					configuredItemSources[i] = append(configuredItemSources[i], src)
				}
				itemSourceChanges[i] = append(itemSourceChanges[i], ch...)
				if applyErr != nil {
					itemSourceErr[i] = fmt.Errorf("prepare APT source %s: %w", src.Name, applyErr)
					break
				}
			}
		}
		if stateDirty {
			if saveErr := a.saveOwnership(st); saveErr != nil {
				unlock()
				return nil, saveErr
			}
		}
		unlock()
	}

	// Pre-check which packages are already installed via dpkg-query.
	installedMap := a.queryInstalledPackages(packages)

	needsAnyInstall := false
	for i, item := range items {
		if itemSourceErr[i] != nil {
			continue
		}
		for _, pkg := range item.effectivePackages() {
			if !installedMap[pkg] {
				needsAnyInstall = true
				break
			}
		}
		if needsAnyInstall {
			break
		}
	}

	// Step (b): run apt-get update once when a source changed, a configured
	// source is missing its release index, or lists are stale/unpopulated.
	if needsAnyInstall || sourcesChanged || settings.Update {
		allConfigured := append([]APTSource(nil), configuredSettingsSources...)
		for i := range items {
			if itemSourceErr[i] == nil {
				allConfigured = append(allConfigured, configuredItemSources[i]...)
			}
		}
		listsStatus, refreshErr := a.ensureListsFresh(ctx, cc, settings, getOpts, maxAge, sourcesChanged, allConfigured)
		if refreshErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			results := make([]sdk.Result, 0, len(items))
			for i, item := range items {
				msg := refreshErr.Error()
				if itemSourceErr[i] != nil {
					msg = itemSourceErr[i].Error()
				}
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusFailed,
					Changes: itemSourceChanges[i],
					Error:   msg,
				})
			}
			return results, nil
		}

		// Verify release indexes for every DevEx-configured source after the
		// refresh so a repository that apt-get update silently skipped, or that
		// --offline cannot fetch, never lets a package install from the
		// distribution instead.
		if listsStatus == "refreshed" || listsStatus == "fresh" || cc.Options.Offline {
			for _, src := range configuredSettingsSources {
				if idxErr := a.verifySourceIndexes(ctx, src); idxErr != nil {
					results := make([]sdk.Result, 0, len(items))
					for i, item := range items {
						msg := idxErr.Error()
						if itemSourceErr[i] != nil {
							msg = itemSourceErr[i].Error()
						}
						results = append(results, sdk.Result{
							Item:    item.itemID(),
							Status:  sdk.StatusFailed,
							Changes: itemSourceChanges[i],
							Error:   msg,
						})
					}
					return results, nil
				}
			}
			for i := range items {
				if itemSourceErr[i] != nil {
					continue
				}
				for _, src := range configuredItemSources[i] {
					if idxErr := a.verifySourceIndexes(ctx, src); idxErr != nil {
						itemSourceErr[i] = idxErr
						break
					}
				}
			}
		}
	}

	var installIndices []int
	var packagesToInstall []string
	seenInstallPkg := make(map[string]bool)
	var debconfLines []string
	for i, item := range items {
		if itemSourceErr[i] != nil {
			continue
		}
		needsInstall := false
		for _, pkg := range item.effectivePackages() {
			if !installedMap[pkg] {
				needsInstall = true
				if !seenInstallPkg[pkg] {
					seenInstallPkg[pkg] = true
					packagesToInstall = append(packagesToInstall, pkg)
				}
			}
		}
		if needsInstall {
			installIndices = append(installIndices, i)
			debconfLines = append(debconfLines, item.Debconf...)
		}
	}

	// Step (c): debconf preseeds before package installation.
	if len(debconfLines) > 0 {
		cc.Progress("", "Applying debconf preseeds...", 15)
		if err := a.applyDebconf(ctx, cc, debconfLines); err != nil {
			return nil, fmt.Errorf("apply debconf preseeds: %w", err)
		}
	}

	// Step (d) & (e): combined apt-get install -y of missing packages; on failure with
	// multiple items, retry each item individually without another update.
	itemInstallErr := make([]error, len(items))
	if len(packagesToInstall) > 0 {
		cc.Progress("", fmt.Sprintf("Running apt-get install for %d package(s)...", len(packagesToInstall)), 60)
		a.getLogger().Printf("Installing packages: %s\n", strings.Join(packagesToInstall, ", "))

		batchArgs := a.buildInstallArgs(getOpts, settings, packagesToInstall)
		if err := a.execMutation(ctx, cc, "install", batchArgs...); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if len(installIndices) == 1 {
				itemInstallErr[installIndices[0]] = fmt.Errorf("failed to install packages [%s]: %w", strings.Join(packagesToInstall, ", "), err)
			} else {
				a.getLogger().Warning("Combined apt-get install failed (%v); retrying items individually", err)
				for _, idx := range installIndices {
					var missing []string
					for _, pkg := range items[idx].effectivePackages() {
						if !installedMap[pkg] {
							missing = append(missing, pkg)
						}
					}
					if len(missing) == 0 {
						continue
					}
					singleArgs := a.buildInstallArgs(getOpts, settings, missing)
					if retryErr := a.execMutation(ctx, cc, "install", singleArgs...); retryErr != nil {
						if ctx.Err() != nil {
							return nil, ctx.Err()
						}
						itemInstallErr[idx] = fmt.Errorf("failed to install packages [%s]: %w", strings.Join(missing, ", "), retryErr)
					}
				}
			}
		}
	}

	// Step (f): one result per item, with source + package changes and versions.
	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		id := item.itemID()
		if itemSourceErr[i] != nil {
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusFailed,
				Changes: itemSourceChanges[i],
				Error:   itemSourceErr[i].Error(),
			})
			continue
		}
		if itemInstallErr[i] != nil {
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusFailed,
				Changes: itemSourceChanges[i],
				Error:   itemInstallErr[i].Error(),
			})
			continue
		}

		pkgs := item.effectivePackages()
		allPreinstalled := true
		for _, pkg := range pkgs {
			if !installedMap[pkg] {
				allPreinstalled = false
				break
			}
		}

		if allPreinstalled {
			version := ""
			if len(pkgs) == 1 {
				if installed, v, err := a.packageState(pkgs[0]); err == nil && installed {
					version = v
				}
			}
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusAlreadyInstalled,
				Version: version,
				Changes: itemSourceChanges[i],
			})
			continue
		}

		var verifyErr error
		pkgChanges := packageChanges(pkgs, "installed")
		for j, pkg := range pkgs {
			installed, version, err := a.packageState(pkg)
			if err != nil {
				a.getLogger().Warning("Failed to verify installation of %s: %v", pkg, err)
			} else if !installed {
				verifyErr = fmt.Errorf("installation verification failed for package: %s", pkg)
				break
			}
			pkgChanges[j].Version = version
		}
		changes := append(append([]sdk.Change{}, itemSourceChanges[i]...), pkgChanges...)
		if verifyErr != nil {
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusFailed,
				Changes: itemSourceChanges[i],
				Error:   verifyErr.Error(),
			})
			continue
		}
		res := sdk.Result{
			Item:    id,
			Status:  sdk.StatusInstalled,
			Changes: changes,
		}
		if len(pkgChanges) == 1 {
			res.Version = pkgChanges[0].Version
		}
		results = append(results, res)
	}

	cc.Progress("", "APT install completed", 100)
	return results, nil
}

func (a *APTInstaller) buildInstallArgs(getOpts []string, settings APTSettings, pkgs []string) []string {
	args := make([]string, 0, len(getOpts)+len(pkgs)+3)
	args = append(args, getOpts...)
	args = append(args, "install", "-y")
	if settings.FixBroken {
		args = append(args, "--fix-broken")
	}
	args = append(args, pkgs...)
	return args
}

func (a *APTInstaller) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := a.collectValidatedPackages(items); err != nil {
		return nil, err
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	var alreadyInstalled []sdk.Result
	var toInstall []APTItem
	for _, item := range items {
		allPresent := true
		version := ""
		pkgs := item.effectivePackages()
		for _, pkg := range pkgs {
			installed, v, err := a.packageState(pkg)
			if err != nil {
				return nil, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			if !installed {
				allPresent = false
				break
			}
			if len(pkgs) == 1 {
				version = v
			}
		}
		if allPresent {
			alreadyInstalled = append(alreadyInstalled, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusAlreadyInstalled,
				Version: version,
			})
		} else {
			toInstall = append(toInstall, item)
		}
	}

	if len(toInstall) == 0 {
		return alreadyInstalled, nil
	}

	installedResults, err := a.handleInstall(ctx, cc, toInstall, settings)
	return append(alreadyInstalled, installedResults...), err
}

func (a *APTInstaller) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := a.collectValidatedPackages(items); err != nil {
		return nil, err
	}
	getOpts, err := validateGetOptions(settings.GetOptions)
	if err != nil {
		return nil, err
	}
	itemValidationErr := make([]error, len(items))
	for i, item := range items {
		for _, src := range item.Sources {
			if err := validateSourceName(src.Name); err != nil {
				itemValidationErr[i] = fmt.Errorf("invalid source for %s: %w", item.itemID(), err)
				break
			}
		}
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for i, item := range items {
			if itemValidationErr[i] != nil {
				results = append(results, sdk.Result{
					Item:   item.itemID(),
					Status: sdk.StatusFailed,
					Error:  itemValidationErr[i].Error(),
				})
				continue
			}
			changes := packageChanges(item.effectivePackages(), "remove")
			changes = append(changes, a.plannedSourceChanges(item.Sources, "remove")...)
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: changes,
			})
		}
		return results, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	var packagesToRemove []string
	seen := make(map[string]bool)
	itemHasInstalled := make([]bool, len(items))
	for i, item := range items {
		if itemValidationErr[i] != nil {
			continue
		}
		for _, pkg := range item.effectivePackages() {
			installed, err := a.isPackageInstalled(pkg)
			if err != nil {
				a.getLogger().Warning("Failed to check installation status of %s: %v", pkg, err)
				installed = true
			}
			if installed {
				itemHasInstalled[i] = true
				if name := bareName(pkg); !seen[name] {
					seen[name] = true
					packagesToRemove = append(packagesToRemove, name)
				}
			} else {
				a.getLogger().Printf("Package %s is not installed, skipping\n", pkg)
			}
		}
	}

	if len(packagesToRemove) > 0 {
		subcmd := "remove"
		if settings.Purge {
			subcmd = "purge"
		}
		cmdArgs := append(append([]string{}, getOpts...), subcmd, "-y")
		cmdArgs = append(cmdArgs, packagesToRemove...)
		cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packagesToRemove, ", ")), 50)
		if err := a.execMutation(ctx, cc, "remove", cmdArgs...); err != nil {
			return nil, fmt.Errorf("failed to remove packages [%s]: %w", strings.Join(packagesToRemove, ", "), err)
		}
		if settings.Autoremove {
			autoArgs := append(append([]string{}, getOpts...), "autoremove", "-y")
			if err := a.execMutation(ctx, cc, "remove", autoArgs...); err != nil {
				a.getLogger().Warning("Failed to autoremove unused packages: %v", err)
			}
		}
	}

	hasSources := false
	for i, item := range items {
		if itemValidationErr[i] == nil && len(item.Sources) > 0 {
			hasSources = true
			break
		}
	}
	var st *ownershipState
	var unlock func()
	if hasSources {
		var lockErr error
		unlock, lockErr = a.lockOwnership()
		if lockErr != nil {
			return nil, lockErr
		}
		st, err = a.loadOwnership()
		if err != nil {
			unlock()
			return nil, err
		}
	}

	stateDirty := false
	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		id := item.itemID()
		if itemValidationErr[i] != nil {
			results = append(results, sdk.Result{
				Item:   id,
				Status: sdk.StatusFailed,
				Error:  itemValidationErr[i].Error(),
			})
			continue
		}
		var changes []sdk.Change
		if itemHasInstalled[i] {
			changes = append(changes, packageChanges(item.effectivePackages(), "removed")...)
		}
		var sourceErr error
		if len(item.Sources) > 0 {
			srcChanges, dirty, rmErr := a.removeSourcesForItem(ctx, id, item.Sources, st)
			if dirty {
				stateDirty = true
			}
			changes = append(changes, srcChanges...)
			sourceErr = rmErr
		}
		if sourceErr != nil {
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusFailed,
				Changes: changes,
				Error:   sourceErr.Error(),
			})
			continue
		}
		if !itemHasInstalled[i] && !hasRemovedChange(changes) {
			results = append(results, sdk.Result{
				Item:    id,
				Status:  sdk.StatusNotInstalled,
				Changes: changes,
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    id,
			Status:  sdk.StatusRemoved,
			Changes: changes,
		})
	}

	if stateDirty {
		if err := a.saveOwnership(st); err != nil {
			if unlock != nil {
				unlock()
			}
			return results, err
		}
	}
	if unlock != nil {
		unlock()
	}

	if len(packagesToRemove) > 0 {
		a.getLogger().Success("Successfully removed packages: %s", strings.Join(packagesToRemove, ", "))
	}
	return results, nil
}

func (a *APTInstaller) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes APT package lists, use upgrade to update packages")
	}
	getOpts, err := validateGetOptions(settings.GetOptions)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "apt", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}
	cc.Progress("", "Updating package lists...", 50)
	a.getLogger().Println("Updating package lists...")
	args := append(append([]string{}, getOpts...), "update")
	if err := a.execMutation(ctx, cc, "update", args...); err != nil {
		return nil, fmt.Errorf("failed to update package lists: %w", err)
	}
	a.getLogger().Success("Package lists updated successfully")
	return []sdk.Result{{Item: "apt", Status: sdk.StatusUpgraded}}, nil
}

func (a *APTInstaller) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	getOpts, err := validateGetOptions(settings.GetOptions)
	if err != nil {
		return nil, err
	}

	hasSources := len(settings.Sources) > 0
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("invalid upgrade package %q", item.ID)
		}
		for _, pkg := range pkgs {
			trimmed := strings.TrimSpace(pkg)
			if trimmed == "" || strings.HasPrefix(trimmed, "-") {
				return nil, fmt.Errorf("invalid upgrade package %q", pkg)
			}
			if err := a.validatePackageName(trimmed); err != nil {
				return nil, fmt.Errorf("invalid upgrade package %q: %w", pkg, err)
			}
		}
		hasSources = hasSources || len(item.Sources) > 0
	}
	results := make([]sdk.Result, max(len(items), 1))
	if cc.Options.DryRun {
		if len(items) == 0 {
			return []sdk.Result{{Item: "apt", Status: sdk.StatusPlanned}}, nil
		}
		for i, item := range items {
			results[i] = sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned, Changes: packageChanges(item.effectivePackages(), "upgrade")}
		}
		return results, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}
	if hasSources && !cc.Options.Offline {
		unlock, err := a.lockOwnership()
		if err != nil {
			return nil, err
		}
		st, err := a.loadOwnership()
		if err != nil {
			unlock()
			return nil, err
		}
		dirty := false
		renew := func(sources []APTSource, result *sdk.Result) error {
			for _, src := range sources {
				change, err := a.renewExpiredKey(ctx, src, st)
				if err != nil {
					return err
				}
				if change != nil {
					dirty = true
					result.Changes = append(result.Changes, *change)
				}
			}
			return nil
		}
		err = renew(settings.Sources, &results[0])
		if err == nil {
			for i, item := range items {
				if itemErr := renew(item.Sources, &results[i]); itemErr != nil {
					results[i].Item = item.itemID()
					results[i].Status = sdk.StatusFailed
					results[i].Error = itemErr.Error()
				}
			}
		}
		if dirty {
			err = errors.Join(err, a.saveOwnership(st))
		}
		unlock()
		if err != nil {
			return nil, err
		}
	}
	var packages []string
	seen := make(map[string]bool)
	for i, item := range items {
		if results[i].Status == sdk.StatusFailed {
			continue
		}
		for _, pkg := range item.effectivePackages() {
			trimmed := strings.TrimSpace(pkg)
			if !seen[trimmed] {
				seen[trimmed] = true
				packages = append(packages, trimmed)
			}
		}
	}
	if len(items) > 0 && len(packages) == 0 {
		return results, nil
	}
	// Keep each item's own key failure when the shared apt-get call fails.
	fail := func(err error) ([]sdk.Result, error) {
		if len(items) == 0 {
			return nil, err
		}
		for i, item := range items {
			if results[i].Status != sdk.StatusFailed {
				results[i].Item, results[i].Status, results[i].Error = item.itemID(), sdk.StatusFailed, err.Error()
			}
		}
		return results, err
	}
	if len(items) == 0 {
		a.getLogger().Println("Upgrading installed packages...")
	}
	if !cc.Options.Offline {
		if len(items) > 0 {
			cc.Progress("", "Updating package lists...", 20)
		}
		updateArgs := append(append([]string{}, getOpts...), "update")
		if err := a.execMutation(ctx, cc, "update", updateArgs...); err != nil {
			return fail(fmt.Errorf("failed to update package lists: %w", err))
		}
	}

	if len(items) > 0 {
		upgradeArgs := append(append([]string{}, getOpts...), "install", "--only-upgrade", "-y")
		upgradeArgs = append(upgradeArgs, packages...)
		cc.Progress("", fmt.Sprintf("Upgrading packages: %s", strings.Join(packages, ", ")), 60)
		var upgradeErr error
		if a.isUnattended(cc) {
			upgradeErr = a.execMutation(ctx, cc, "upgrade", upgradeArgs...)
		} else {
			upgradeErr = sdk.ExecCommandWithTimeoutAndOperation(ctx, a.GetTimeout("upgrade"), "upgrade", true, "apt-get", upgradeArgs...)
		}
		if upgradeErr != nil {
			return fail(fmt.Errorf("failed to upgrade packages: %w", upgradeErr))
		}

		for i, item := range items {
			if results[i].Status == sdk.StatusFailed {
				continue
			}
			result := a.versionedResult(item, sdk.StatusUpgraded, "upgraded")
			result.Changes = append(results[i].Changes, result.Changes...)
			results[i] = result
		}
		return results, nil
	}
	upgradeArgs := append(append([]string{}, getOpts...), "upgrade", "-y")
	if err := a.execMutation(ctx, cc, "upgrade", upgradeArgs...); err != nil {
		return nil, fmt.Errorf("failed to upgrade packages: %w", err)
	}
	a.getLogger().Success("Packages upgraded successfully")
	results[0].Item = "apt"
	results[0].Status = sdk.StatusUpgraded
	return results, nil
}

func (a *APTInstaller) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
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
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	searchTerm := strings.Join(terms, " ")
	a.getLogger().Printf("Searching for: %s\n", searchTerm)

	timeout := a.GetTimeout("search")
	operationCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	commandArgs := []string{"search", searchTerm}
	err := sdk.ExecOperationWithContext(operationCtx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "apt", commandArgs...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(operationCtx.Err(), context.DeadlineExceeded) {
		return nil, &sdk.TimeoutError{Command: "apt", Args: commandArgs, Timeout: timeout, Operation: "search"}
	}
	if err != nil {
		return nil, err
	}
	return cc.ItemResults(searchTerm, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (a *APTInstaller) handleList(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	cmdArgs := []string{"list"}
	switch {
	case settings.Upgradable:
		cmdArgs = append(cmdArgs, "--upgradable")
	case settings.Manual:
		cmdArgs = append(cmdArgs, "--manual-installed")
	case settings.Installed || len(items) == 0:
		cmdArgs = append(cmdArgs, "--installed")
	}
	for _, item := range items {
		cmdArgs = append(cmdArgs, item.effectivePackages()...)
	}

	if err := a.ExecManagerCommand(ctx, "search", false, cmdArgs...); err != nil {
		return nil, err
	}
	return cc.ItemResults("apt", sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (a *APTInstaller) handleInfo(ctx context.Context, _ *sdk.CommandContext, items []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no package specified")
	}
	if _, err := a.collectValidatedPackages(items); err != nil {
		return nil, err
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	var failures []error
	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		if i > 0 {
			fmt.Println("---")
		}
		status, err := a.showPackages(ctx, item.effectivePackages())
		result := sdk.Result{Item: item.itemID(), Status: status}
		if err != nil {
			result.Error = err.Error()
			failures = append(failures, err)
		}
		results = append(results, result)
	}
	return results, errors.Join(failures...)
}

// showPackages prints the packages of one item and returns whether they are
// installed. apt also shows a package that is only available. The error covers
// every package apt could not show.
func (a *APTInstaller) showPackages(ctx context.Context, packages []string) (sdk.ResultStatus, error) {
	status := sdk.StatusInstalled
	var failures []error
	for _, pkg := range packages {
		a.getLogger().Printf("Package information for: %s\n", pkg)
		showErr := sdk.ExecCommandWithContext(ctx, false, "apt", "show", pkg)
		if showErr != nil {
			failures = append(failures, fmt.Errorf("failed to get info for %s: %w", pkg, showErr))
		}
		installed, _, _, err := a.queryPackageState(pkg)
		if err != nil {
			failures = append(failures, err)
		}
		switch {
		case err != nil || (installed && showErr != nil):
			status = sdk.StatusFailed
		case !installed && status != sdk.StatusFailed:
			status = sdk.StatusNotInstalled
		}
	}
	return status, errors.Join(failures...)
}

func (a *APTInstaller) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := a.collectValidatedPackages(items); err != nil {
		return nil, err
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		var data []byte
		version := ""
		pkgs := item.effectivePackages()
		for _, pkg := range pkgs {
			installed, v, residual, err := a.queryPackageState(pkg)
			if err != nil {
				return results, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			if len(pkgs) == 1 {
				version = v
			}
			if residual {
				data = []byte(`{"residual":true}`)
			}
			if installed {
				a.getLogger().Success("Package %s is installed", pkg)
			} else {
				a.getLogger().ErrorMsg("Package %s is not installed", pkg)
				allInstalled = false
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Data:    data,
			Item:    item.itemID(),
			Status:  status,
			Version: version,
		})
	}

	return results, nil
}

func (a *APTInstaller) handleDescribe(_ context.Context, cc *sdk.CommandContext, targetCommand string, items []APTItem, settings APTSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-apt",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	defaultArch := defaultHostArch(cc)
	addSourceDescriptions := func(sources []APTSource) error {
		deduped, err := a.validateAndDedupeSources(sources, defaultArch)
		if err != nil {
			return err
		}
		for _, src := range deduped {
			keyPath := a.keyringFilePath(src.Name)
			sourcePath := a.sourceFilePath(src.Name)
			desc.Actions = append(desc.Actions,
				sdk.PlannedAction{
					Kind:   sdk.ActionFile,
					Target: keyPath,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Install pinned GPG key at %s", keyPath),
				},
				sdk.PlannedAction{
					Kind:   sdk.ActionRepository,
					Target: sourcePath,
					Scope:  sdk.ScopeSystem,
					Detail: describeAPTSource(src, sourcePath),
				},
			)
			if src.Pin != nil {
				pinPath := a.pinFilePath(src.Name)
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionFile,
					Target: pinPath,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Configure APT preferences pin in %s", pinPath),
				})
			}
		}
		return nil
	}

	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := a.collectValidatedPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		if err := addSourceDescriptions(settings.Sources); err != nil {
			return sdk.Description{}, err
		}
		for _, item := range items {
			if err := addSourceDescriptions(item.Sources); err != nil {
				return sdk.Description{}, err
			}
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Install APT package %s", pkg),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		pkgs, err := a.collectValidatedPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove APT package %s", pkg),
			})
		}
		for _, item := range items {
			for _, src := range item.Sources {
				if err := validateSourceName(src.Name); err != nil {
					return sdk.Description{}, err
				}
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionRepository,
					Target: a.sourceFilePath(src.Name),
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Remove DevEx-owned APT source %s and unused keyring %s", a.sourceFilePath(src.Name), a.keyringFilePath(src.Name)),
				})
			}
		}
		return desc, nil
	case sdk.CommandUpgrade:
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "apt",
				Scope:  sdk.ScopeSystem,
				Detail: "Upgrade installed APT packages",
			})
			return desc, nil
		}
		pkgs, err := a.collectValidatedPackages(items)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, pkg := range pkgs {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: pkg,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Upgrade APT package %s", pkg),
			})
		}
		return desc, nil
	case "update":
		if len(items) > 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it refreshes APT package lists, use upgrade to update packages")
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "apt",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh APT package lists",
		})
		return desc, nil
	case "add-repository":
		if err := addSourceDescriptions(settings.Sources); err != nil {
			return sdk.Description{}, err
		}
		for _, item := range items {
			if err := addSourceDescriptions(item.Sources); err != nil {
				return sdk.Description{}, err
			}
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "apt",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh APT package lists if needed",
		})
		return desc, nil
	case "remove-repository":
		var allSources []APTSource
		allSources = append(allSources, settings.Sources...)
		for _, item := range items {
			allSources = append(allSources, item.Sources...)
		}
		if len(allSources) == 0 {
			return sdk.Description{}, fmt.Errorf("remove-repository requires at least one source")
		}
		for _, src := range allSources {
			if err := validateSourceName(src.Name); err != nil {
				return sdk.Description{}, err
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionRepository,
				Target: a.sourceFilePath(src.Name),
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove DevEx-owned APT source %s and unused keyring %s", a.sourceFilePath(src.Name), a.keyringFilePath(src.Name)),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func (a *APTInstaller) isUnattended(cc *sdk.CommandContext) bool {
	return (cc != nil && cc.Options.Unattended) || sdk.Unattended()
}

func (a *APTInstaller) execMutation(ctx context.Context, cc *sdk.CommandContext, operation string, args ...string) error {
	if !a.isUnattended(cc) {
		return a.ExecManagerCommand(ctx, operation, true, args...)
	}
	opCtx, cancel := context.WithTimeout(ctx, a.GetTimeout(operation))
	defer cancel()
	return sdk.RunOperation(
		opCtx,
		sdk.ExecutionRequest{
			Privilege:  sdk.OperationPrivilege{Scope: sdk.ScopeSystem},
			Name:       "apt-get",
			Args:       args,
			Unattended: true,
			Env:        []string{"DEBIAN_FRONTEND=noninteractive"},
		},
		sdk.OperationIO{Stdout: os.Stdout, Stderr: os.Stderr},
	)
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
