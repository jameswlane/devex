package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// AppimageItem is the per-item payload accepted by the AppImage plugin.
type AppimageItem struct {
	sdk.PackagesItem
	URL             string                   `json:"url,omitempty" devex:"source=url,description=URL of the AppImage to download"`
	Verification    sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Checksum or signature the download must match"`
	InstalledBinary string                   `json:"installed_binary,omitempty" devex:"description=File name the AppImage is installed as"`
	CLI             bool                     `json:"cli,omitempty" devex:"description=Install into ~/.local/bin as a command-line tool"`
	GUI             bool                     `json:"gui,omitempty" devex:"description=Install into ~/Applications with a desktop entry (the default)"`
}

// binaryName is the file name the item installs as. A command-line request
// (devex plugin run ... install nvim --url=...) names it by the item id.
func (i AppimageItem) binaryName() string {
	if i.InstalledBinary != "" {
		return i.InstalledBinary
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.ID
}

// resultID is the id a result answers: the request item's id, or its
// binary name when the request named none.
func (i AppimageItem) resultID() string {
	if i.ID != "" {
		return i.ID
	}
	return i.binaryName()
}

func (i AppimageItem) effectiveValues() []string {
	if name := i.binaryName(); name != "" {
		return []string{name}
	}
	return nil
}

// AppimageSettings holds provider-wide settings for AppImage commands.
type AppimageSettings struct {
	sdk.SettingsBase
	URL string `json:"url,omitempty" devex:"source=url,description=AppImage URL for a single command-line request"`
	CLI bool   `json:"cli,omitempty" devex:"description=Install into ~/.local/bin as a command-line tool"`
	GUI bool   `json:"gui,omitempty" devex:"description=Install into ~/Applications with a desktop entry (the default)"`
}

const pluginName = "package-manager-appimage"

// AppimagePlugin implements the AppImage package manager over protocol v2.
type AppimagePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[AppimageItem, AppimageSettings]
	logger   sdk.Logger
}

func (p *AppimagePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[AppimageItem, AppimageSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.Handle("validate-url", p.handleValidateURL)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *AppimagePlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (p *AppimagePlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *AppimagePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	// AppImages and their desktop entries live in the home of the user who ran sudo.
	if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emit); handled || err != nil {
		return results, err
	}
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

type appImageInstallSpec struct {
	id           string
	downloadURL  string
	binaryName   string
	location     string
	verification sdk.ArtifactVerification
}

func extractAppImageOptions(item AppimageItem, settings AppimageSettings) (string, sdk.ArtifactVerification, error) {
	location := "gui"
	if settings.CLI || item.CLI {
		location = "cli"
	}
	if item.GUI {
		location = "gui"
	}
	v := item.Verification
	for key, val := range item.Options {
		switch key {
		case "cli":
			if b, ok := val.(bool); ok && b {
				location = "cli"
			}
		case "gui":
			if b, ok := val.(bool); ok && b {
				location = "gui"
			}
		}
	}
	v, err := sdk.VerificationFromOptions(v, item.Options)
	if err != nil {
		return location, v, err
	}
	return location, v, nil
}

func resolveAppImageInstallSpecs(items []AppimageItem, settings AppimageSettings) ([]appImageInstallSpec, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("usage: <binary_name> --url=<download_url> [flags]")
	}

	specs := make([]appImageInstallSpec, 0, len(items))
	for _, item := range items {
		loc, ver, err := extractAppImageOptions(item, settings)
		if err != nil {
			return nil, err
		}
		downloadURL, binaryName := item.URL, item.binaryName()
		if downloadURL == "" && len(items) == 1 {
			// devex plugin run package-manager-appimage install nvim --url=https://...
			downloadURL = settings.URL
		}
		if downloadURL == "" || binaryName == "" {
			return nil, fmt.Errorf("an AppImage item needs url and installed_binary")
		}
		// The result answers the request item; without an ID it is keyed by name.
		id := item.ID
		if id == "" {
			id = binaryName
		}
		specs = append(specs, appImageInstallSpec{
			id:           id,
			downloadURL:  downloadURL,
			binaryName:   binaryName,
			location:     loc,
			verification: ver,
		})
	}
	return specs, nil
}

func (p *AppimagePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, settings AppimageSettings) ([]sdk.Result, error) {
	return p.installSpecs(ctx, cc, items, settings, false)
}

func (p *AppimagePlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, settings AppimageSettings) ([]sdk.Result, error) {
	return p.installSpecs(ctx, cc, items, settings, false)
}

// handleUpgrade reinstalls an AppImage pinned by checksum or signature when the
// catalog moved it to a new pin. It downloads unpinned ones again, whose URL
// names the vendor's current release, and reinstalls them when the file changed.
func (p *AppimagePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, settings AppimageSettings) ([]sdk.Result, error) {
	specs, err := resolveAppImageInstallSpecs(items, settings)
	if err != nil {
		return nil, err
	}
	var results []sdk.Result
	var reinstall []AppimageItem
	for i, spec := range specs {
		if err := p.validateAppImageParameters(spec.downloadURL, spec.binaryName); err != nil {
			return nil, fmt.Errorf("parameter validation failed: %w", err)
		}
		installed, err := p.isAppImageInstalled(spec.binaryName)
		if err != nil {
			return nil, err
		}
		// Upgrade never installs an absent AppImage. An unpinned URL is
		// mutable, so fetching it again is the upgrade.
		if !installed {
			results = append(results, sdk.Result{Item: spec.id, Status: sdk.StatusNotInstalled})
			continue
		}
		pin, err := sdk.LatestPin(ctx, spec.downloadURL, spec.verification, sdk.FetchOptionsFrom(cc))
		if err != nil {
			return results, fmt.Errorf("failed to check %s for an upgrade: %w", spec.id, err)
		}
		if !pin.IsPinned() {
			reinstall = append(reinstall, items[i])
			continue
		}
		decision, err := sdk.DecideArtifactUpgrade(pluginName, spec.id, pin, installed)
		if err != nil {
			return nil, err
		}
		switch decision {
		case sdk.UpgradeNotInstalled:
			results = append(results, sdk.Result{Item: spec.id, Status: sdk.StatusNotInstalled})
		case sdk.UpgradeSkip:
			results = append(results, sdk.Result{Item: spec.id, Status: sdk.StatusAlreadyInstalled})
		default:
			reinstall = append(reinstall, items[i])
		}
	}
	if len(reinstall) == 0 {
		return results, nil
	}
	installed, err := p.installSpecs(ctx, cc, reinstall, settings, true)
	for i := range installed {
		if installed[i].Status == sdk.StatusInstalled {
			installed[i].Status = sdk.StatusUpgraded
		}
	}
	return append(results, installed...), err
}

func (p *AppimagePlugin) installSpecs(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, settings AppimageSettings, forceReinstall bool) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	specs, err := resolveAppImageInstallSpecs(items, settings)
	if err != nil {
		return nil, err
	}
	for _, spec := range specs {
		if err := p.validateAppImageParameters(spec.downloadURL, spec.binaryName); err != nil {
			return nil, fmt.Errorf("parameter validation failed: %w", err)
		}
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(specs))
		for _, spec := range specs {
			results = append(results, sdk.Result{
				Item:   spec.id,
				Status: sdk.StatusPlanned,
				Changes: []sdk.Change{{
					Kind:   "appimage",
					Action: "install",
					Name:   spec.binaryName,
				}},
			})
		}
		return results, nil
	}

	results := make([]sdk.Result, 0, len(specs))
	for _, spec := range specs {
		cc.Progress(spec.id, fmt.Sprintf("Installing AppImage: %s as %s", spec.downloadURL, spec.binaryName), 30)
		p.logger.Printf("Installing AppImage: %s as %s\n", spec.downloadURL, spec.binaryName)

		if !forceReinstall {
			if installed, err := p.isAppImageInstalled(spec.binaryName); err != nil {
				p.logger.Warning("Failed to check installation status: %v", err)
			} else if installed && p.installedFromPin(spec) {
				p.logger.Printf("AppImage %s is already installed, skipping\n", spec.binaryName)
				results = append(results, sdk.Result{
					Item:   spec.id,
					Status: sdk.StatusAlreadyInstalled,
				})
				continue
			}
		}

		// An unpinned URL can serve the installed file again (#914).
		unpinnedUpgrade := forceReinstall && !sdk.PinOf(spec.downloadURL, spec.verification).IsPinned()
		verified, replaced, err := p.installAppImage(ctx, spec.downloadURL, spec.binaryName, spec.location, spec.verification, sdk.FetchOptionsFrom(cc), unpinnedUpgrade)
		if err != nil {
			return results, fmt.Errorf("failed to install AppImage: %w", err)
		}
		if err := sdk.RecordArtifactPin(pluginName, spec.id, sdk.InstalledPin(spec.downloadURL, spec.verification, verified)); err != nil {
			p.logger.Warning("could not record the installed artifact for %s: %v", spec.id, err)
		}
		if !replaced {
			p.logger.Printf("AppImage %s is already the file %s serves\n", spec.binaryName, spec.downloadURL)
			results = append(results, sdk.Result{Item: spec.id, Status: sdk.StatusAlreadyInstalled})
			continue
		}

		p.logger.Success("AppImage %s installed successfully", spec.binaryName)
		results = append(results, sdk.Result{
			Item:   spec.id,
			Status: sdk.StatusInstalled,
			Changes: []sdk.Change{{
				Kind:   "appimage",
				Action: "installed",
				Name:   spec.binaryName,
				Detail: verified.Detail(),
			}},
		})
	}
	return results, nil
}

// installedFromPin reports whether an installed AppImage needs no new
// download: it is unpinned, or it was installed from the item's current pin.
func (p *AppimagePlugin) installedFromPin(spec appImageInstallSpec) bool {
	pin := sdk.PinOf(spec.downloadURL, spec.verification)
	if !pin.IsPinned() {
		return true
	}
	decision, err := sdk.DecideArtifactUpgrade(pluginName, spec.id, pin, true)
	return err == nil && decision == sdk.UpgradeSkip
}

// handleUninstall removes AppImage applications.
func (p *AppimagePlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, _ AppimageSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var names, ids []string
	for _, item := range items {
		for _, name := range item.effectiveValues() {
			names = append(names, name)
			ids = append(ids, item.resultID())
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no AppImage names specified")
	}

	for _, binaryName := range names {
		if err := p.validateBinaryName(binaryName); err != nil {
			return nil, fmt.Errorf("invalid binary name '%s': %w", binaryName, err)
		}
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(names))
		for i, name := range names {
			results = append(results, sdk.Result{
				Item:   ids[i],
				Status: sdk.StatusPlanned,
				Changes: []sdk.Change{{
					Kind:   "appimage",
					Action: "remove",
					Name:   name,
				}},
			})
		}
		return results, nil
	}

	p.logger.Printf("Removing AppImages: %s\n", strings.Join(names, ", "))

	var failures []error
	results := make([]sdk.Result, 0, len(names))
	for i, binaryName := range names {
		removed, err := p.removeAppImage(binaryName)
		if err == nil {
			if err := sdk.ForgetArtifactPin(pluginName, ids[i]); err != nil {
				p.logger.Warning("could not forget the installed artifact for %s: %v", ids[i], err)
			}
		}
		switch {
		case err != nil:
			wrapped := fmt.Errorf("failed to remove AppImage %s: %w", binaryName, err)
			failures = append(failures, wrapped)
			results = append(results, sdk.Result{
				Item:   ids[i],
				Status: sdk.StatusFailed,
				Error:  wrapped.Error(),
			})
		case !removed:
			results = append(results, sdk.Result{Item: ids[i], Status: sdk.StatusNotInstalled})
		default:
			results = append(results, sdk.Result{
				Item:   ids[i],
				Status: sdk.StatusRemoved,
				Changes: []sdk.Change{{
					Kind:   "appimage",
					Action: "removed",
					Name:   binaryName,
				}},
			})
		}
	}

	return results, errors.Join(failures...)
}

// removeAppImage removes one AppImage from both install locations and its
// desktop entry, and reports whether there was anything to remove. Each failed
// removal is logged as it happens and returned.
func (p *AppimagePlugin) removeAppImage(binaryName string) (removed bool, err error) {
	installed, lookupErr := p.isAppImageInstalled(binaryName)
	if lookupErr != nil {
		p.logger.Warning("Failed to check installation status: %v", lookupErr)
	} else if !installed {
		p.logger.Printf("AppImage %s is not installed, checking desktop entry\n", binaryName)
	}

	homeDir := os.Getenv("HOME")
	gui := filepath.Join(homeDir, "Applications", binaryName)
	var failures []error
	remove := func(label, path string) {
		ok, err := p.removeFile(label, path)
		if err != nil {
			failures = append(failures, err)
		}
		removed = removed || ok
	}

	if installed || lookupErr != nil {
		remove("from GUI location", gui)
		remove("from CLI location", filepath.Join(homeDir, ".local", "bin", binaryName))
	}
	unconfirmed := lookupErr != nil && !removed
	for _, dir := range desktopEntryDirs() {
		entry := filepath.Join(dir, binaryName+".desktop")
		// An entry that starts something else belongs to another application.
		own, err := startsProgram(entry, gui)
		if err != nil {
			p.logger.Warning("Failed to read desktop entry: %v", err)
			failures = append(failures, fmt.Errorf("read desktop entry: %w", err))
		}
		if own {
			remove("desktop entry", entry)
		}
	}

	if len(failures) > 0 {
		return false, errors.Join(failures...)
	}
	if unconfirmed {
		return false, fmt.Errorf("could not confirm removal: %w", lookupErr)
	}
	if removed {
		p.logger.Success("AppImage %s removed successfully", binaryName)
	} else {
		p.logger.Printf("⚠️ AppImage %s not found\n", binaryName)
	}
	return removed, nil
}

// removeFile removes the file at path, and reports whether there was one. A
// folder is not an AppImage and stays.
func (p *AppimagePlugin) removeFile(label, path string) (bool, error) {
	info, err := os.Lstat(path) // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
	if err == nil && info.IsDir() {
		return false, nil
	}
	err = os.Remove(path) // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		p.logger.Warning("Failed to remove %s: %v", label, err)
		return false, err
	}
	return true, nil
}

// handleList lists installed AppImages.
func (p *AppimagePlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []AppimageItem, _ AppimageSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	homeDir := os.Getenv("HOME")
	locations := []struct {
		heading string
		dir     string
	}{
		{"🖥️ GUI Applications (~/Applications):\n", filepath.Join(homeDir, "Applications")},
		{"⚙️ CLI Tools (~/.local/bin):\n", filepath.Join(homeDir, ".local", "bin")},
	}

	p.logger.Printf("Installed AppImages:\n")

	var failures []error
	for _, location := range locations {
		p.logger.Printf("\n")
		p.logger.Printf("%s", location.heading)
		if err := p.listAppImagesInDir(location.dir); err != nil {
			p.logger.Printf("  (Error reading directory: %v)\n", err)
			failures = append(failures, fmt.Errorf("failed to list AppImages in %s: %w", location.dir, err))
		}
	}

	if err := errors.Join(failures...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "appimage", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks if AppImages are installed, reporting per-item results with exit 0.
func (p *AppimagePlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []AppimageItem, _ AppimageSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var names, ids []string
	for _, item := range items {
		for _, name := range item.effectiveValues() {
			names = append(names, name)
			ids = append(ids, item.resultID())
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no AppImage name specified")
	}

	for _, binaryName := range names {
		if err := p.validateBinaryName(binaryName); err != nil {
			return nil, fmt.Errorf("invalid binary name: %w", err)
		}
	}

	results := make([]sdk.Result, 0, len(names))
	for i, binaryName := range names {
		installed, err := p.isAppImageInstalled(binaryName)
		if err != nil {
			return results, fmt.Errorf("failed to check whether AppImage %s is installed: %w", binaryName, err)
		}
		if installed {
			p.logger.Printf("AppImage %s is installed\n", binaryName)
			results = append(results, sdk.Result{Item: ids[i], Status: sdk.StatusInstalled})
		} else {
			results = append(results, sdk.Result{Item: ids[i], Status: sdk.StatusNotInstalled})
		}
	}
	return results, nil
}

// handleValidateURL validates AppImage download URLs.
func (p *AppimagePlugin) handleValidateURL(ctx context.Context, _ *sdk.CommandContext, items []AppimageItem, _ AppimageSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var urls []string
	for _, item := range items {
		if item.URL != "" {
			urls = append(urls, item.URL)
			continue
		}
		urls = append(urls, item.effectiveValues()...)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("no URL specified")
	}

	var failures []error
	results := make([]sdk.Result, 0, len(urls))
	for _, downloadURL := range urls {
		p.logger.Printf("Validating URL: %s\n", downloadURL)
		if err := p.validateURLAccessibility(ctx, downloadURL); err != nil {
			p.logger.Printf("❌ %s: %v\n", downloadURL, err)
			wrapped := fmt.Errorf("URL validation failed for %s: %w", downloadURL, err)
			failures = append(failures, wrapped)
			results = append(results, sdk.Result{Item: downloadURL, Status: sdk.StatusFailed, Error: wrapped.Error()})
		} else {
			p.logger.Printf("✅ %s: URL is accessible\n", downloadURL)
			results = append(results, sdk.Result{Item: downloadURL, Status: sdk.StatusInstalled})
		}
	}

	return results, errors.Join(failures...)
}

func (p *AppimagePlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []AppimageItem, settings AppimageSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-appimage",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade:
		specs, err := resolveAppImageInstallSpecs(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, spec := range specs {
			if err := p.validateAppImageParameters(spec.downloadURL, spec.binaryName); err != nil {
				return sdk.Description{}, fmt.Errorf("parameter validation failed: %w", err)
			}
			desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{
				URL:          spec.downloadURL,
				Verification: spec.verification,
			})
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: spec.binaryName,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Install AppImage %s (%s)", spec.binaryName, spec.location),
			})
		}
		return desc, nil
	case sdk.CommandUninstall:
		var names []string
		for _, item := range items {
			names = append(names, item.effectiveValues()...)
		}
		if len(names) == 0 {
			return sdk.Description{}, fmt.Errorf("no AppImage names specified")
		}
		for _, name := range names {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: name,
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Remove AppImage %s", name),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// isAppImageInstalled checks if an AppImage is installed in either location.
func (p *AppimagePlugin) isAppImageInstalled(binaryName string) (bool, error) {
	homeDir := os.Getenv("HOME")
	var lookupErr error
	for _, path := range []string{
		filepath.Join(homeDir, "Applications", binaryName),
		filepath.Join(homeDir, ".local", "bin", binaryName),
	} {
		info, err := os.Stat(path) // #nosec G703 -- a file in the user's own Applications or .local/bin folder; the binary name is validated
		switch {
		case err == nil:
			if !info.IsDir() && info.Mode()&0o111 != 0 {
				return true, nil
			}
		case errors.Is(err, fs.ErrNotExist):
		default:
			if lookupErr == nil {
				lookupErr = fmt.Errorf("check %s: %w", path, err)
			}
		}
	}

	if lookupErr != nil {
		return false, lookupErr
	}
	return false, nil
}

// listAppImagesInDir lists AppImages in a given directory.
func (p *AppimagePlugin) listAppImagesInDir(dir string) error {
	files, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		p.logger.Printf("  (No AppImages found)\n")
		return nil
	}
	if err != nil {
		return err
	}

	count := 0
	var failures []error
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		info, err := file.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("inspect %s: %w", filepath.Join(dir, file.Name()), err))
			continue
		}
		if info.Mode()&0o111 != 0 {
			p.logger.Printf("  %s (%s)\n", file.Name(), p.formatFileSize(info.Size()))
			count++
		}
	}

	if count == 0 && len(failures) == 0 {
		p.logger.Printf("  (No AppImages found)\n")
	}

	return errors.Join(failures...)
}

// formatFileSize formats file size in human-readable format.
func (p *AppimagePlugin) formatFileSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}
