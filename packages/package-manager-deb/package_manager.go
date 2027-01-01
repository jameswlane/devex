package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// DebItem is the per-item payload accepted by the DEB plugin.
type DebItem struct {
	sdk.DownloadItemBase
	URL          string                   `json:"url,omitempty" devex:"source=url,description=URL of the .deb package to download and install"`
	Verification sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Checksum or signature the download must match"`
	TargetDir    string                   `json:"target_dir,omitempty" devex:"description=Directory the extract command unpacks into"`
}

// installSources returns what dpkg installs: the item's url when it has one,
// otherwise its packages (local .deb files or URLs).
func (i DebItem) installSources() []string {
	if i.URL != "" {
		return []string{i.URL}
	}
	return i.effectivePackages()
}

func (i DebItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i DebItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return ""
}

// DebSettings holds provider-wide settings for DEB commands.
type DebSettings struct {
	sdk.SettingsBase
	Force        bool   `json:"force,omitempty" devex:"description=Force the operation"`
	NoDeps       bool   `json:"no_deps,omitempty" devex:"description=Do not install missing dependencies first"`
	DownloadOnly bool   `json:"download_only,omitempty" devex:"description=Download packages without installing them"`
	Purge        bool   `json:"purge,omitempty" devex:"description=Remove configuration files on uninstall"`
	TargetDir    string `json:"target_dir,omitempty" devex:"description=Directory the extract command unpacks into"`
}

// DebInstaller implements DEB package installer functionality over protocol v2.
type DebInstaller struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[DebItem, DebSettings]
	logger   sdk.Logger
}

func (d *DebInstaller) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[DebItem, DebSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, d.handleInstall)
	prov.Handle(sdk.CommandInstall, d.handleInstall)
	prov.Handle(sdk.CommandUninstall, d.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, d.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, d.handleUpgrade)
	prov.Handle(sdk.CommandList, d.handleList)
	prov.Handle("info", d.handleInfo)
	prov.Handle("list-files", d.handleListFiles)
	prov.Handle("verify", d.handleVerify)
	prov.Handle("extract", d.handleExtract)
	prov.HandleDescribe(d.handleDescribe)
	d.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (d *DebInstaller) Info() sdk.PluginInfo {
	if d.provider != nil {
		return d.provider.Info()
	}
	return d.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (d *DebInstaller) Schema() map[string]any {
	if d.provider == nil {
		d.initProvider(d.PackageManagerPlugin.Info())
	}
	return d.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (d *DebInstaller) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if d.provider == nil {
		d.initProvider(d.PackageManagerPlugin.Info())
	}
	return d.provider.ExecuteRequest(ctx, req, emit)
}

func (d *DebInstaller) checkAvailable() error {
	if !d.IsAvailable() {
		return fmt.Errorf("dpkg is not available on this system")
	}
	return nil
}

const pluginName = "package-manager-deb"

// extractDebVerification returns the item's verification, with any
// command-line verification flags (devex plugin run) applied on top.
func extractDebVerification(item DebItem, _ DebSettings) (sdk.ArtifactVerification, error) {
	return sdk.VerificationFromOptions(item.Verification, item.Options)
}

// handleUpgrade reinstalls a package pinned by checksum or signature when the
// catalog moved it to a new pin. It downloads unpinned packages again, whose
// URL names the vendor's current release, and reinstalls them when the file
// changed. A failed upgrade leaves the old version installed. Each package is
// upgraded on its own, so one that fails does not stop the others.
func (d *DebInstaller) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []DebItem, settings DebSettings) ([]sdk.Result, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	results := make([]sdk.Result, 0, len(items))
	var failures []error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		result, err := d.upgradeItem(ctx, cc, item, settings)
		if err != nil {
			result = sdk.Result{Item: item.itemID(), Status: sdk.StatusFailed, Error: err.Error()}
			failures = append(failures, fmt.Errorf("%s: %w", item.itemID(), err))
		}
		results = append(results, result)
	}
	return results, errors.Join(failures...)
}

func (d *DebInstaller) upgradeItem(ctx context.Context, cc *sdk.CommandContext, item DebItem, settings DebSettings) (sdk.Result, error) {
	result := sdk.Result{Item: item.itemID()}
	v, err := extractDebVerification(item, settings)
	if err != nil {
		return result, err
	}
	// A local .deb named on the command line is installed as asked.
	if item.URL != "" {
		for _, pkg := range item.effectivePackages() {
			installed, err := d.isPackageInstalled(ctx, pkg)
			if err != nil {
				return result, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			// Upgrade never installs an absent package. An unpinned URL is
			// mutable (for example releases/latest), so fetching it again is
			// the upgrade.
			if !installed {
				result.Status = sdk.StatusNotInstalled
				return result, nil
			}
		}
		pin, err := sdk.LatestPin(ctx, item.URL, v, sdk.FetchOptionsFrom(cc))
		if err != nil {
			return result, fmt.Errorf("failed to check for an upgrade: %w", err)
		}
		if pin.IsPinned() {
			decision, err := sdk.DecideArtifactUpgrade(pluginName, item.itemID(), pin, true)
			if err != nil {
				return result, err
			}
			if decision == sdk.UpgradeSkip {
				result.Status = sdk.StatusAlreadyInstalled
				return result, nil
			}
		}
	}
	results, err := d.installItems(ctx, cc, []DebItem{item}, settings, true)
	if err != nil {
		return result, err
	}
	result = results[0]
	if result.Status == sdk.StatusInstalled {
		result.Status = sdk.StatusUpgraded
	}
	return result, nil
}

// handleInstall installs .deb packages with dependency resolution.
func (d *DebInstaller) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []DebItem, settings DebSettings) ([]sdk.Result, error) {
	return d.installItems(ctx, cc, items, settings, false)
}

func (d *DebInstaller) installItems(ctx context.Context, cc *sdk.CommandContext, items []DebItem, settings DebSettings, upgrade bool) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}

	type installTarget struct {
		item         DebItem
		sources      []string
		verification sdk.ArtifactVerification
	}
	targets := make([]installTarget, 0, len(items))
	totalSources := 0

	for _, item := range items {
		sources := item.installSources()
		if len(sources) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		v, err := extractDebVerification(item, settings)
		if err != nil {
			return nil, err
		}
		// Verification describes one artifact, so a verified item names one.
		if len(v.Arguments()) > 0 && len(sources) != 1 {
			return nil, fmt.Errorf("verification metadata for %s requires exactly one artifact", item.itemID())
		}
		totalSources += len(sources)
		targets = append(targets, installTarget{item: item, sources: sources, verification: v})
	}
	if totalSources == 0 {
		return nil, fmt.Errorf("no packages specified")
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(targets))
		for _, t := range targets {
			results = append(results, sdk.Result{
				Item:   t.item.itemID(),
				Status: sdk.StatusPlanned,
			})
		}
		return results, nil
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	type resolvedFile struct {
		target       int
		path         string
		verification sdk.ArtifactVerification
		verified     *sdk.VerificationResult
		previous     *installedPackage
	}
	var debFiles []resolvedFile
	tempFiles := make(map[string]bool)
	defer func() {
		for f := range tempFiles {
			d.cleanupTempFile(f)
		}
	}()

	for i, t := range targets {
		for _, arg := range t.sources {
			if strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://") {
				d.logger.Printf("Downloading package from: %s\n", arg)
				temporary, err := os.CreateTemp("", "devex-*.deb")
				if err != nil {
					return nil, fmt.Errorf("failed to create temporary file: %w", err)
				}
				localPath := temporary.Name()
				_ = temporary.Close()
				tempFiles[localPath] = true
				verified, err := sdk.FetchArtifact(ctx, arg, localPath, t.verification, sdk.FetchOptionsFrom(cc), d.downloadDebFile)
				if err != nil {
					return nil, fmt.Errorf("failed to download %s: %w", arg, err)
				}
				fmt.Fprintf(os.Stderr, "Download verification: checksum=%t signature=%t (false means skipped)\n", verified.ChecksumVerified, verified.SignatureVerified)
				debFiles = append(debFiles, resolvedFile{target: i, path: localPath, verification: t.verification, verified: &verified})
			} else {
				if err := d.validateFilePath(arg); err != nil {
					return nil, fmt.Errorf("invalid file path %s: %w", arg, err)
				}
				debFiles = append(debFiles, resolvedFile{target: i, path: arg, verification: t.verification})
			}
		}
	}

	for i, rf := range debFiles {
		if rf.verified != nil {
			continue
		}
		verified, err := sdk.VerifyArtifact(ctx, rf.path, rf.verification)
		if err != nil {
			return nil, fmt.Errorf("download integrity verification failed: %w", err)
		}
		debFiles[i].verified = &verified
		fmt.Fprintf(os.Stderr, "Download verification: checksum=%t signature=%t (false means skipped)\n", verified.ChecksumVerified, verified.SignatureVerified)
	}

	unchanged := make(map[int]bool)
	if upgrade {
		changed := debFiles[:0]
		for _, rf := range debFiles {
			item := targets[rf.target].item
			previous, same, err := d.comparePackage(ctx, item, rf.path, rf.verification)
			if err != nil {
				return nil, err
			}
			if same {
				d.logger.Printf("%s already is the package %s serves\n", item.itemID(), item.URL)
				unchanged[rf.target] = true
				// The next upgrade can then tell from the checksum file alone.
				if rf.verification.ChecksumURL != "" {
					d.record(item, rf.path, rf.verification, *rf.verified, cc.Options.NoCache)
				}
				continue
			}
			rf.previous = previous
			changed = append(changed, rf)
		}
		debFiles = changed
	}

	d.logger.Println("Verifying packages...")
	// dpkg -i unpacks a package before it checks dependencies, which breaks the
	// version it replaces. An upgrade therefore stops here instead.
	stopUpgrade := func(cause error) error {
		if settings.NoDeps {
			return nil
		}
		for _, rf := range debFiles {
			if rf.previous != nil {
				return fmt.Errorf("%w; %s %s is still installed", cause, rf.previous.name, rf.previous.version)
			}
		}
		return nil
	}
	var depList []missingDependency
	seen := make(map[missingDependency]bool)
	for _, rf := range debFiles {
		deps, err := d.getMissingDependencies(ctx, rf.path)
		if err != nil {
			if stop := stopUpgrade(fmt.Errorf("failed to check dependencies for %s: %w", rf.path, err)); stop != nil {
				return nil, stop
			}
			d.logger.Warning("Failed to check dependencies for %s: %v", rf.path, err)
			continue
		}
		for _, dep := range deps {
			if !seen[dep] {
				seen[dep] = true
				depList = append(depList, dep)
			}
		}
	}

	if len(depList) > 0 && !settings.NoDeps {
		d.logger.Printf("Installing missing dependencies: %v\n", dependencySpecs(depList))
		if err := d.installDependencies(ctx, depList, cc.Options.Offline); err != nil {
			if stop := stopUpgrade(err); stop != nil {
				return nil, stop
			}
			d.logger.Warning("Failed to install some dependencies (continuing; dpkg -i reports any that remain unmet): %v", err)
		}
	}

	for _, rf := range debFiles {
		cc.Progress("", fmt.Sprintf("Installing package: %s", rf.path), 70)
		d.logger.Printf("Installing package: %s\n", rf.path)
		if err := sdk.ExecCommandWithContext(ctx, true, "dpkg", "-i", rf.path); err != nil {
			installErr := fmt.Errorf("failed to install %s: %w", rf.path, err)
			// apt-get install -f may remove the package it cannot repair, so
			// an upgrade goes back to the old version instead.
			if rf.previous != nil {
				return nil, d.restorePackage(ctx, *rf.previous, installErr)
			}
			d.logger.Warning("Installation failed, attempting to fix dependencies...")
			if fixErr := sdk.ExecCommandWithContext(ctx, true, "apt-get", "install", "-f", "-y"); fixErr != nil {
				d.logger.ErrorMsg("Failed to fix dependencies: %v", fixErr)
				return nil, errors.Join(installErr, fmt.Errorf("dependency repair with apt-get install -f failed: %w", fixErr))
			}
			return nil, installErr
		}
		if item := targets[rf.target].item; item.URL != "" {
			d.record(item, rf.path, rf.verification, *rf.verified, cc.Options.NoCache)
		}
	}

	if len(debFiles) > 0 {
		d.logger.Success("Successfully installed %d package(s)", len(debFiles))
	}
	details := make(map[int]map[string]any, len(debFiles))
	for _, rf := range debFiles {
		details[rf.target] = rf.verified.Detail()
	}
	results := make([]sdk.Result, 0, len(targets))
	for i, t := range targets {
		if unchanged[i] {
			results = append(results, sdk.Result{Item: t.item.itemID(), Status: sdk.StatusAlreadyInstalled})
			continue
		}
		changes := packageChanges(t.sources, "installed")
		for j := range changes {
			changes[j].Detail = details[i]
		}
		results = append(results, sdk.Result{
			Item:    t.item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: changes,
		})
	}
	return results, nil
}

// handleUninstall removes installed packages.
func (d *DebInstaller) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []DebItem, settings DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}

	var allPkgs []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := d.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name '%s': %w", pkg, err)
			}
			allPkgs = append(allPkgs, pkg)
		}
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
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	d.logger.Printf("Removing packages: %s\n", strings.Join(allPkgs, ", "))
	dpkgFlag := "-r"
	if settings.Purge {
		dpkgFlag = "-P"
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		removedAny := false
		for _, pkg := range item.effectivePackages() {
			installed, err := d.isPackageInstalled(ctx, pkg)
			if err != nil {
				return results, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			if !installed {
				d.logger.Printf("Package %s is not installed, skipping\n", pkg)
				continue
			}
			if err := sdk.ExecCommandWithContext(ctx, true, "dpkg", dpkgFlag, pkg); err != nil {
				return results, fmt.Errorf("failed to remove package %s: %w", pkg, err)
			}
			removedAny = true
		}
		status := sdk.StatusNotInstalled
		var changes []sdk.Change
		if removedAny {
			status = sdk.StatusRemoved
			changes = packageChanges(item.effectivePackages(), "removed")
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  status,
			Changes: changes,
		})
	}

	d.logger.Success("Successfully removed packages")
	return results, nil
}

func (d *DebInstaller) handleList(ctx context.Context, _ *sdk.CommandContext, items []DebItem, _ DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}
	if err := sdk.ExecCommandWithContext(ctx, false, "dpkg-query", "-W"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "deb", Status: sdk.StatusInstalled}}, nil
}

// handleInfo shows information about a .deb package.
func (d *DebInstaller) handleInfo(ctx context.Context, _ *sdk.CommandContext, items []DebItem, _ DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var all []string
	for _, item := range items {
		all = append(all, item.effectivePackages()...)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no package file specified")
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	for _, debFile := range all {
		d.logger.Printf("Package information for: %s\n", debFile)
		if d.isLocalFile(debFile) {
			if err := sdk.ExecCommandWithContext(ctx, false, "dpkg-deb", "-I", debFile); err != nil {
				return nil, fmt.Errorf("failed to get info for %s: %w", debFile, err)
			}
		} else {
			if err := sdk.ExecCommandWithContext(ctx, false, "dpkg", "-s", debFile); err != nil {
				return nil, installedQueryError(debFile, err)
			}
		}
		if len(all) > 1 {
			fmt.Println("---")
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
	}
	return results, nil
}

// handleListFiles lists files in a .deb package.
func (d *DebInstaller) handleListFiles(ctx context.Context, _ *sdk.CommandContext, items []DebItem, _ DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var all []string
	for _, item := range items {
		all = append(all, item.effectivePackages()...)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no package file specified")
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	for _, debFile := range all {
		d.logger.Printf("Files in package: %s\n", debFile)
		if d.isLocalFile(debFile) {
			if err := sdk.ExecCommandWithContext(ctx, false, "dpkg-deb", "-c", debFile); err != nil {
				return nil, fmt.Errorf("failed to list files for %s: %w", debFile, err)
			}
		} else {
			if err := sdk.ExecCommandWithContext(ctx, false, "dpkg", "-L", debFile); err != nil {
				return nil, installedQueryError(debFile, err)
			}
		}
		if len(all) > 1 {
			fmt.Println("---")
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
	}
	return results, nil
}

// handleVerify verifies package integrity and dependencies.
func (d *DebInstaller) handleVerify(ctx context.Context, _ *sdk.CommandContext, items []DebItem, _ DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var all []string
	for _, item := range items {
		all = append(all, item.effectivePackages()...)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no package file specified")
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	for _, debFile := range all {
		if err := d.validateFilePath(debFile); err != nil {
			return nil, fmt.Errorf("package file validation failed for %s: %w", debFile, err)
		}
		d.logger.Printf("Verifying package: %s\n", debFile)
		if err := sdk.ExecCommandWithContext(ctx, false, "dpkg-deb", "--info", debFile); err != nil {
			d.logger.ErrorMsg("Package integrity check failed for %s", debFile)
			return nil, err
		}
		deps, err := d.getMissingDependencies(ctx, debFile)
		if err != nil {
			return nil, fmt.Errorf("failed to check dependencies for %s: %w", debFile, err)
		}
		if len(deps) > 0 {
			d.logger.Warning("Missing dependencies: %s", strings.Join(dependencySpecs(deps), ", "))
		} else {
			d.logger.Success("All dependencies are satisfied")
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
	}
	return results, nil
}

// handleIsInstalled checks if packages are installed, returning per-item results with exit 0.
func (d *DebInstaller) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []DebItem, _ DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := d.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name '%s': %w", pkg, err)
			}
		}
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		var data []byte
		var version string
		for _, pkg := range item.effectivePackages() {
			installed, v, residual, err := d.queryPackageState(ctx, pkg)
			if len(item.effectivePackages()) == 1 {
				version = v
			}
			if err != nil {
				return results, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
			}
			if residual {
				data = []byte(`{"residual":true}`)
			}
			if installed {
				d.logger.Success("Package %s is installed", pkg)
				continue
			}
			if strings.HasSuffix(pkg, ".deb") {
				return results, fmt.Errorf("cannot confirm whether %s is installed: dpkg-query needs the package name, not a .deb file name", pkg)
			}
			d.logger.ErrorMsg("Package %s is not installed", pkg)
			allInstalled = false
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Data:   data,
			Item:   item.itemID(),
			Status: status, Version: version,
		})
	}
	return results, nil
}

// handleExtract extracts .deb package contents without installing.
func (d *DebInstaller) handleExtract(ctx context.Context, cc *sdk.CommandContext, items []DebItem, settings DebSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 || len(items[0].effectivePackages()) == 0 {
		return nil, fmt.Errorf("no package file specified")
	}
	var args []string
	for _, item := range items {
		args = append(args, item.effectivePackages()...)
	}
	optionDir, _ := items[0].Options["target_dir"].(string)
	targetDir := cmp.Or(items[0].TargetDir, optionDir, settings.TargetDir)
	if len(items) > 2 || len(args) > 2 {
		return nil, fmt.Errorf("extract takes a package file and an optional target directory")
	}
	// The setting can come from the plugins block in config.yaml.
	if len(args) == 2 && targetDir != "" {
		return nil, fmt.Errorf("extract got a target directory as an argument and another from --target-dir or your config; give only one")
	}
	debFile := args[0]
	if err := d.validateFilePath(debFile); err != nil {
		return nil, fmt.Errorf("package file validation failed: %w", err)
	}
	if len(args) == 2 {
		targetDir = args[1]
	} else if targetDir == "" {
		targetDir = "."
	}
	if targetDir != "." {
		if err := d.validateFilePath(targetDir); err != nil {
			return nil, fmt.Errorf("target directory validation failed: %w", err)
		}
	}
	if err := d.checkAvailable(); err != nil {
		return nil, err
	}

	if err := d.extractPackage(ctx, debFile, targetDir); err != nil {
		return nil, err
	}
	return cc.ItemResults(debFile, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (d *DebInstaller) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []DebItem, settings DebSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-deb",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade:
		if len(items) == 0 {
			return sdk.Description{}, fmt.Errorf("no packages specified")
		}
		for _, item := range items {
			v, err := extractDebVerification(item, settings)
			if err != nil {
				return sdk.Description{}, err
			}
			for _, src := range item.installSources() {
				if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
					desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{URL: src, Verification: v})
				}
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: src,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Install DEB package %s", src),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		if len(items) == 0 {
			return sdk.Description{}, fmt.Errorf("no packages specified")
		}
		for _, item := range items {
			for _, pkg := range item.effectivePackages() {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Remove DEB package %s", pkg),
				})
			}
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// isPackageInstalled checks if a package is installed.
func (d *DebInstaller) isPackageInstalled(ctx context.Context, packageName string) (bool, error) {
	ok, _, err := d.packageState(ctx, packageName)
	return ok, err
}

func (d *DebInstaller) packageState(ctx context.Context, packageName string) (bool, string, error) {
	installed, version, _, err := d.queryPackageState(ctx, packageName)
	return installed, version, err
}

// A successful query with no installed record still describes existing dpkg
// state. Only exit 1 establishes absence for automatic compensation.
func (d *DebInstaller) queryPackageState(ctx context.Context, packageName string) (installed bool, version string, residual bool, err error) {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "dpkg-query", "-W", "-f=${Status}\t${Version}", packageName)
	if err != nil {
		if dpkgPackageAbsent(err) {
			return false, "", false, nil
		}
		return false, "", false, fmt.Errorf("dpkg-query failed for %s: %w", packageName, err)
	}
	for _, line := range strings.Split(output, "\n") {
		status, v, _ := strings.Cut(line, "\t")
		fields := strings.Fields(status)
		if len(fields) == 3 && fields[1] == "ok" && fields[2] == "installed" {
			return true, strings.TrimSpace(v), false, nil
		}
	}
	return false, "", true, nil
}

func dpkgPackageAbsent(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

func installedQueryError(pkg string, err error) error {
	if dpkgPackageAbsent(err) {
		return fmt.Errorf("package %s not found (neither as file nor installed package): %w", pkg, err)
	}
	return fmt.Errorf("failed to query installed package %s: %w", pkg, err)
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
