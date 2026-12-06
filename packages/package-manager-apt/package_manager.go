// Package main implements the APT package manager plugin for the DevEx CLI.
// This plugin provides Debian/Ubuntu package management with repository
// management, GPG key handling, and security validation over plugin protocol v2.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"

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
	KeyURL         string `json:"key_url,omitempty" devex:"source=key,description=URL of the signing key this repository is trusted by"`
	KeyPath        string `json:"key_path,omitempty"`
	SourceLine     string `json:"source_line,omitempty" devex:"source=repository,description=APT source line the packages are installed from"`
	SourceFile     string `json:"source_file,omitempty"`
	RequireDearmor bool   `json:"require_dearmor,omitempty"`
	Query          string `json:"query,omitempty"`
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
	if i.SourceFile != "" {
		return i.SourceFile
	}
	return i.Query
}

// APTSettings holds provider-wide settings for APT commands.
type APTSettings struct {
	Yes            bool   `json:"yes,omitempty"`
	Update         bool   `json:"update,omitempty"`
	SkipUpdate     bool   `json:"skip_update,omitempty"`
	FixBroken      bool   `json:"fix_broken,omitempty"`
	Purge          bool   `json:"purge,omitempty"`
	Autoremove     bool   `json:"autoremove,omitempty"`
	Installed      bool   `json:"installed,omitempty"`
	Upgradable     bool   `json:"upgradable,omitempty"`
	Manual         bool   `json:"manual,omitempty"`
	Query          string `json:"query,omitempty"`
	KeyURL         string `json:"key_url,omitempty" devex:"source=key,description=URL of the signing key this repository is trusted by"`
	KeyPath        string `json:"key_path,omitempty"`
	SourceLine     string `json:"source_line,omitempty" devex:"source=repository,description=APT source line the packages are installed from"`
	SourceFile     string `json:"source_file,omitempty"`
	RequireDearmor bool   `json:"require_dearmor,omitempty"`
	FixIssues      bool   `json:"fix_issues,omitempty"`
	Verbose        bool   `json:"verbose,omitempty"`
}

// APTInstaller implements APT package manager functionality as a protocol v2 plugin.
type APTInstaller struct {
	*sdk.PackageManagerPlugin
	provider      *sdk.Provider[APTItem, APTSettings]
	logger        sdk.Logger
	aptVersion    *APTVersion
	versionCached bool
}

func (a *APTInstaller) initProvider(info sdk.PluginInfo) {
	p := sdk.NewProvider[APTItem, APTSettings](info)
	p.Handle(sdk.CommandEnsureInstalled, a.handleEnsureInstalled)
	p.Handle(sdk.CommandInstall, a.handleInstall)
	p.Handle(sdk.CommandUninstall, a.handleUninstall)
	p.Handle(sdk.CommandIsInstalled, a.handleIsInstalled)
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

// getLogger returns the logger, or a silent logger if none is set.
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

// isPackageInstalled checks if a package is installed using dpkg-query.
func (a *APTInstaller) isPackageInstalled(packageName string) (bool, error) {
	installed, _, err := a.packageState(packageName)
	return installed, err
}

// packageState reports whether a package is installed and its version.
func (a *APTInstaller) packageState(packageName string) (bool, string, error) {
	if err := a.validatePackageName(packageName); err != nil {
		return false, "", err
	}

	output, err := sdk.ExecCommandOutputWithTimeoutAndOperation(a.GetTimeout("search"), "search", "dpkg-query", "-W", "-f=${Status}\t${Version}\n", packageName)
	if err != nil {
		if dpkgPackageAbsent(err) {
			return false, "", nil
		}
		return false, "", fmt.Errorf("dpkg-query failed for %s: %w", packageName, err)
	}

	// An unqualified name matches one record per installed architecture.
	for _, line := range strings.Split(output, "\n") {
		status, version, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if strings.Contains(status, "install ok installed") {
			return true, version, nil
		}
	}
	return false, "", nil
}

// versionedResult reports each package's installed version in Changes, and
// the item's version when it is a single package; versions are informational,
// so a failed query leaves them empty.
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

// dpkgPackageAbsent reports whether a dpkg-query failure means the package is
// unknown to dpkg. dpkg-query exits 1 when a requested package isn't found and
// 2 on fatal errors; anything else (including timeouts) is a failed query.
func dpkgPackageAbsent(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

// validatePackageAvailability checks if a package is available in repositories.
func (a *APTInstaller) validatePackageAvailability(packageName string) error {
	if err := a.validatePackageName(packageName); err != nil {
		return err
	}

	output, err := sdk.ExecCommandOutputWithTimeoutAndOperation(a.GetTimeout("search"), "search", "apt-cache", "policy", packageName)
	if err != nil {
		return fmt.Errorf("failed to check package availability: %w", err)
	}

	if strings.Contains(output, "Unable to locate package") ||
		strings.Contains(output, "No packages found") ||
		strings.Contains(output, "Package not found") {
		return fmt.Errorf("package '%s' not found in any repository", packageName)
	}

	if !strings.Contains(output, "Candidate:") && !strings.Contains(output, "Version table:") {
		return fmt.Errorf("no installable candidate found for package '%s'", packageName)
	}

	a.getLogger().Debug("Package availability validated", "package", packageName)
	return nil
}

// collectValidatedPackages expands items into a flat deduplicated package list
// after validating every package name.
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

func (a *APTInstaller) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := a.collectValidatedPackages(items)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	cc.Progress("", fmt.Sprintf("Installing packages: %s", strings.Join(packages, ", ")), 10)
	a.getLogger().Printf("Installing packages: %s\n", strings.Join(packages, ", "))

	if !settings.SkipUpdate {
		cc.Progress("", "Updating package lists...", 20)
		a.getLogger().Println("Updating package lists...")
		if err := a.execMutation(ctx, cc, "update", "update"); err != nil {
			a.getLogger().Warning("Failed to update package lists: %v", err)
		}
	}

	if err := a.validatePackagesParallel(packages); err != nil {
		return nil, err
	}

	cmdArgs := []string{"install", "-y"}
	if settings.FixBroken {
		cmdArgs = append(cmdArgs, "--fix-broken")
	}
	cmdArgs = append(cmdArgs, packages...)
	cc.Progress("", fmt.Sprintf("Running apt install for %d package(s)...", len(packages)), 60)
	if err := a.execMutation(ctx, cc, "install", cmdArgs...); err != nil {
		return nil, fmt.Errorf("failed to install packages [%s]: %w", strings.Join(packages, ", "), err)
	}

	results := make([]sdk.Result, 0, len(items))
	var verifyErr error
	for _, item := range items {
		pkgs := item.effectivePackages()
		var itemErr error
		changes := packageChanges(pkgs, "installed")
		for i, pkg := range pkgs {
			installed, version, err := a.packageState(pkg)
			if err != nil {
				a.getLogger().Warning("Failed to verify installation of %s: %v", pkg, err)
			} else if !installed {
				itemErr = fmt.Errorf("installation verification failed for package: %s", pkg)
				break
			}
			changes[i].Version = version
		}
		if itemErr != nil {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusFailed,
				Error:  itemErr.Error(),
			})
			if verifyErr == nil {
				verifyErr = itemErr
			}
			continue
		}
		result := sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled, Changes: changes}
		// An item's version is its package's; a group reports per-package versions in Changes.
		if len(changes) == 1 {
			result.Version = changes[0].Version
		}
		results = append(results, result)
	}

	if verifyErr != nil {
		return results, verifyErr
	}
	cc.Progress("", fmt.Sprintf("Successfully installed packages: %s", strings.Join(packages, ", ")), 100)
	a.getLogger().Success("Successfully installed packages: %s", strings.Join(packages, ", "))
	return results, nil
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
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.effectivePackages(), "remove"),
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
		for _, pkg := range item.effectivePackages() {
			installed, err := a.isPackageInstalled(pkg)
			if err != nil {
				a.getLogger().Warning("Failed to check installation status of %s: %v", pkg, err)
				installed = true
			}
			if installed {
				itemHasInstalled[i] = true
				if !seen[pkg] {
					seen[pkg] = true
					packagesToRemove = append(packagesToRemove, pkg)
				}
			} else {
				a.getLogger().Printf("Package %s is not installed, skipping\n", pkg)
			}
		}
	}

	if len(packagesToRemove) == 0 {
		a.getLogger().Println("No packages to remove")
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusNotInstalled,
			})
		}
		return results, nil
	}

	subcmd := "remove"
	if settings.Purge {
		subcmd = "purge"
	}
	cmdArgs := append([]string{subcmd, "-y"}, packagesToRemove...)
	cc.Progress("", fmt.Sprintf("Removing packages: %s", strings.Join(packagesToRemove, ", ")), 50)
	if err := a.execMutation(ctx, cc, "remove", cmdArgs...); err != nil {
		return nil, fmt.Errorf("failed to remove packages [%s]: %w", strings.Join(packagesToRemove, ", "), err)
	}
	if settings.Autoremove {
		if err := a.execMutation(ctx, cc, "remove", "autoremove", "-y"); err != nil {
			a.getLogger().Warning("Failed to autoremove unused packages: %v", err)
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		if !itemHasInstalled[i] {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusNotInstalled,
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: packageChanges(item.effectivePackages(), "removed"),
		})
	}

	a.getLogger().Success("Successfully removed packages: %s", strings.Join(packagesToRemove, ", "))
	return results, nil
}

func (a *APTInstaller) handleUpdate(ctx context.Context, cc *sdk.CommandContext, _ []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "apt", Status: sdk.StatusPlanned}}, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}
	cc.Progress("", "Updating package lists...", 50)
	a.getLogger().Println("Updating package lists...")
	if err := a.execMutation(ctx, cc, "update", "update"); err != nil {
		return nil, fmt.Errorf("failed to update package lists: %w", err)
	}
	a.getLogger().Success("Package lists updated successfully")
	return []sdk.Result{{Item: "apt", Status: sdk.StatusUpgraded}}, nil
}

func (a *APTInstaller) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Targeted upgrade when specific items are provided.
	if len(items) > 0 {
		var packages []string
		seen := make(map[string]bool)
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
				if !seen[trimmed] {
					seen[trimmed] = true
					packages = append(packages, trimmed)
				}
			}
		}

		if cc.Options.DryRun {
			results := make([]sdk.Result, 0, len(items))
			for _, item := range items {
				results = append(results, sdk.Result{
					Item:    item.itemID(),
					Status:  sdk.StatusPlanned,
					Changes: packageChanges(item.effectivePackages(), "upgrade"),
				})
			}
			return results, nil
		}
		if err := a.checkAvailable(); err != nil {
			return nil, err
		}

		cc.Progress("", "Updating package lists...", 20)
		if err := a.execMutation(ctx, cc, "update", "update"); err != nil {
			return nil, fmt.Errorf("failed to update package lists: %w", err)
		}

		upgradeArgs := append([]string{"install", "--only-upgrade", "-y"}, packages...)
		cc.Progress("", fmt.Sprintf("Upgrading packages: %s", strings.Join(packages, ", ")), 60)
		var err error
		if a.isUnattended(cc) {
			err = a.execMutation(ctx, cc, "upgrade", upgradeArgs...)
		} else {
			err = sdk.ExecCommandWithTimeoutAndOperation(a.GetTimeout("upgrade"), "upgrade", true, "apt-get", upgradeArgs...)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to upgrade packages: %w", err)
		}

		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, a.versionedResult(item, sdk.StatusUpgraded, "upgraded"))
		}
		return results, nil
	}

	// Full system upgrade when no items are supplied.
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "apt", Status: sdk.StatusPlanned}}, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	a.getLogger().Println("Upgrading installed packages...")
	if err := a.execMutation(ctx, cc, "update", "update"); err != nil {
		return nil, fmt.Errorf("failed to update package lists: %w", err)
	}
	if err := a.execMutation(ctx, cc, "upgrade", "upgrade", "-y"); err != nil {
		return nil, fmt.Errorf("failed to upgrade packages: %w", err)
	}
	a.getLogger().Success("Packages upgraded successfully")
	return []sdk.Result{{Item: "apt", Status: sdk.StatusUpgraded}}, nil
}

func (a *APTInstaller) handleSearch(ctx context.Context, _ *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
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
	return []sdk.Result{{Item: searchTerm, Status: sdk.StatusInstalled}}, nil
}

func (a *APTInstaller) handleList(ctx context.Context, _ *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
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

	if err := a.ExecManagerCommand("search", false, cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "apt", Status: sdk.StatusInstalled}}, nil
}

func (a *APTInstaller) handleInfo(ctx context.Context, _ *sdk.CommandContext, items []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no package specified")
	}
	packages, err := a.collectValidatedPackages(items)
	if err != nil {
		return nil, err
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	for i, pkg := range packages {
		a.getLogger().Printf("Package information for: %s\n", pkg)
		if err := sdk.ExecCommandWithContext(ctx, false, "apt", "show", pkg); err != nil {
			a.getLogger().ErrorMsg("Failed to get info for %s: %v", pkg, err)
		}
		if i < len(packages)-1 {
			fmt.Println("---")
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
	}
	return results, nil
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
		version := ""
		pkgs := item.effectivePackages()
		for _, pkg := range pkgs {
			installed, v, err := a.packageState(pkg)
			if err != nil {
				return results, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			if len(pkgs) == 1 {
				version = v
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
			Item:    item.itemID(),
			Status:  status,
			Version: version,
		})
	}

	return results, nil
}

func (a *APTInstaller) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []APTItem, settings APTSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-apt",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		pkgs, err := a.collectValidatedPackages(items)
		if err != nil {
			return sdk.Description{}, err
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
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "apt",
			Scope:  sdk.ScopeSystem,
			Detail: "Refresh APT package lists",
		})
		return desc, nil
	case "add-repository":
		sources, err := extractAPTSources(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, src := range sources {
			desc.Actions = append(desc.Actions,
				sdk.PlannedAction{
					Kind:   sdk.ActionFile,
					Target: src.KeyPath,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Install GPG key at %s", src.KeyPath),
				},
				sdk.PlannedAction{
					Kind:   sdk.ActionRepository,
					Target: src.SourceFile,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Configure APT repository in %s", src.SourceFile),
				},
			)
		}
		return desc, nil
	case "remove-repository":
		sources, err := extractRemoveSources(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, src := range sources {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionRepository,
				Target: src.SourceFile,
				Scope:  sdk.ScopeSystem,
				Detail: fmt.Sprintf("Remove APT repository %s and key %s", src.SourceFile, src.KeyPath),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// validatePackagesParallel validates multiple packages concurrently for better performance.
func (a *APTInstaller) validatePackagesParallel(packages []string) error {
	type validationResult struct {
		pkg       string
		err       error
		installed bool
	}

	const maxWorkers = 5
	workers := maxWorkers
	if len(packages) < workers {
		workers = len(packages)
	}

	packagesChan := make(chan string, len(packages))
	resultsChan := make(chan validationResult, len(packages))

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for pkg := range packagesChan {
				result := validationResult{pkg: pkg}

				if err := a.validatePackageAvailability(pkg); err != nil {
					result.err = fmt.Errorf("package validation failed for '%s': %w", pkg, err)
					resultsChan <- result
					continue
				}

				if installed, err := a.isPackageInstalled(pkg); err == nil {
					result.installed = installed
				}

				resultsChan <- result
			}
		}()
	}

	for _, pkg := range packages {
		packagesChan <- pkg
	}
	close(packagesChan)

	go func() {
		wg.Wait()
		close(resultsChan)
	}()

	var firstError error
	for result := range resultsChan {
		if result.err != nil && firstError == nil {
			firstError = result.err
		}
		if result.installed {
			a.getLogger().Printf("Package %s is already installed, skipping\n", result.pkg)
		}
	}

	return firstError
}

func (a *APTInstaller) isUnattended(cc *sdk.CommandContext) bool {
	return (cc != nil && cc.Options.Unattended) || sdk.Unattended()
}

func (a *APTInstaller) execMutation(ctx context.Context, cc *sdk.CommandContext, operation string, args ...string) error {
	if !a.isUnattended(cc) {
		return a.ExecManagerCommand(operation, true, args...)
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
