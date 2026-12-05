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
	URL                string `json:"url,omitempty"`
	BinaryName         string `json:"binary_name,omitempty"`
	CLI                bool   `json:"cli,omitempty"`
	GUI                bool   `json:"gui,omitempty"`
	ArtifactPath       string `json:"artifact_path,omitempty"`
	VerificationPolicy string `json:"verification_policy,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	SignatureURL       string `json:"signature_url,omitempty"`
	PublicKey          string `json:"public_key,omitempty"`
	SignerFingerprint  string `json:"signer_fingerprint,omitempty"`
}

func (i AppimageItem) effectiveValues() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

// AppimageSettings holds provider-wide settings for AppImage commands.
type AppimageSettings struct {
	CLI                bool   `json:"cli,omitempty"`
	GUI                bool   `json:"gui,omitempty"`
	ArtifactPath       string `json:"artifact_path,omitempty"`
	VerificationPolicy string `json:"verification_policy,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	SignatureURL       string `json:"signature_url,omitempty"`
	PublicKey          string `json:"public_key,omitempty"`
	SignerFingerprint  string `json:"signer_fingerprint,omitempty"`
}

// AppimagePlugin implements the AppImage package manager over protocol v2.
type AppimagePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[AppimageItem, AppimageSettings]
	logger   sdk.Logger
}

// AppImageVersion information.
type AppImageVersion struct {
	Type    string // Type 1 or Type 2
	Version string // Version string if available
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

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *AppimagePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func extractAppImageOptions(item AppimageItem, settings AppimageSettings) (string, sdk.ArtifactVerification, error) {
	location := "gui"
	if settings.CLI || item.CLI {
		location = "cli"
	}
	if item.GUI {
		location = "gui"
	}
	v := sdk.ArtifactVerification{
		CachedPath:    firstNonEmpty(item.ArtifactPath, settings.ArtifactPath),
		Policy:        firstNonEmpty(item.VerificationPolicy, settings.VerificationPolicy),
		SHA256:        firstNonEmpty(item.SHA256, settings.SHA256),
		SignatureURL:  firstNonEmpty(item.SignatureURL, settings.SignatureURL),
		PublicKeyPath: firstNonEmpty(item.PublicKey, settings.PublicKey),
		Fingerprint:   firstNonEmpty(item.SignerFingerprint, settings.SignerFingerprint),
	}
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
		case "artifact_path":
			if s, ok := val.(string); ok {
				v.CachedPath = s
			}
		case "verification_policy":
			if s, ok := val.(string); ok {
				v.Policy = s
			}
		case "sha256":
			if s, ok := val.(string); ok {
				v.SHA256 = s
			}
		case "signature_url":
			if s, ok := val.(string); ok {
				v.SignatureURL = s
			}
		case "public_key":
			if s, ok := val.(string); ok {
				v.PublicKeyPath = s
			}
		case "signer_fingerprint", "fingerprint":
			if s, ok := val.(string); ok {
				v.Fingerprint = s
			}
		}
	}
	if v.Policy != "" && v.Policy != "required" && v.Policy != "optional" {
		return location, v, fmt.Errorf("unknown verification policy %q", v.Policy)
	}
	if v.CachedPath != "" && v.SHA256 == "" {
		return location, v, fmt.Errorf("--artifact-path requires a pinned --sha256")
	}
	return location, v, nil
}

func resolveAppImageInstallSpecs(items []AppimageItem, settings AppimageSettings) ([]appImageInstallSpec, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("usage: <download_url> <binary_name> [flags]")
	}

	// Support the CLI InstallArtifact shape: two positional PackagesItems [url, binaryName]
	// where neither has an explicit URL/BinaryName or 2+ Packages.
	if len(items) == 2 && items[0].URL == "" && items[1].URL == "" && items[0].BinaryName == "" && items[1].BinaryName == "" {
		v0 := items[0].effectiveValues()
		v1 := items[1].effectiveValues()
		if len(v0) == 1 && len(v1) == 1 {
			loc, ver, err := extractAppImageOptions(items[0], settings)
			if err != nil {
				return nil, err
			}
			return []appImageInstallSpec{{
				id:           v1[0],
				downloadURL:  v0[0],
				binaryName:   v1[0],
				location:     loc,
				verification: ver,
			}}, nil
		}
	}

	specs := make([]appImageInstallSpec, 0, len(items))
	for _, item := range items {
		loc, ver, err := extractAppImageOptions(item, settings)
		if err != nil {
			return nil, err
		}
		var downloadURL, binaryName string
		switch {
		case item.URL != "" && item.BinaryName != "":
			downloadURL, binaryName = item.URL, item.BinaryName
		case item.URL != "" && item.ID != "":
			downloadURL, binaryName = item.URL, item.ID
		case len(item.Packages) >= 2:
			downloadURL, binaryName = item.Packages[0], item.Packages[1]
		default:
			return nil, fmt.Errorf("usage: <download_url> <binary_name> [flags]")
		}
		specs = append(specs, appImageInstallSpec{
			id:           binaryName,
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

func (p *AppimagePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, settings AppimageSettings) ([]sdk.Result, error) {
	results, err := p.installSpecs(ctx, cc, items, settings, true)
	if err != nil {
		return results, err
	}
	for i := range results {
		if results[i].Status == sdk.StatusInstalled {
			results[i].Status = sdk.StatusUpgraded
		}
	}
	return results, nil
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
			} else if installed && len(spec.verification.Arguments()) == 0 {
				p.logger.Printf("AppImage %s is already installed, skipping\n", spec.binaryName)
				results = append(results, sdk.Result{
					Item:   spec.id,
					Status: sdk.StatusAlreadyInstalled,
				})
				continue
			}
		}

		if spec.verification.CachedPath == "" {
			if err := p.validateURLAccessibility(ctx, spec.downloadURL); err != nil {
				return results, fmt.Errorf("URL validation failed: %w", err)
			}
		}

		if err := p.installAppImage(ctx, spec.downloadURL, spec.binaryName, spec.location, spec.verification); err != nil {
			return results, fmt.Errorf("failed to install AppImage: %w", err)
		}

		p.logger.Success("AppImage %s installed successfully", spec.binaryName)
		results = append(results, sdk.Result{
			Item:   spec.id,
			Status: sdk.StatusInstalled,
			Changes: []sdk.Change{{
				Kind:   "appimage",
				Action: "installed",
				Name:   spec.binaryName,
			}},
		})
	}
	return results, nil
}

// handleUninstall removes AppImage applications.
func (p *AppimagePlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []AppimageItem, _ AppimageSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var names []string
	for _, item := range items {
		if item.BinaryName != "" {
			names = append(names, item.BinaryName)
			continue
		}
		names = append(names, item.effectiveValues()...)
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
		for _, name := range names {
			results = append(results, sdk.Result{
				Item:   name,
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
	for _, binaryName := range names {
		if err := p.removeAppImage(binaryName); err != nil {
			wrapped := fmt.Errorf("failed to remove AppImage %s: %w", binaryName, err)
			failures = append(failures, wrapped)
			results = append(results, sdk.Result{
				Item:   binaryName,
				Status: sdk.StatusFailed,
				Error:  wrapped.Error(),
			})
		} else {
			results = append(results, sdk.Result{
				Item:   binaryName,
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
// desktop entry. Each failed removal is logged as it happens and returned.
func (p *AppimagePlugin) removeAppImage(binaryName string) error {
	installed, lookupErr := p.isAppImageInstalled(binaryName)
	if lookupErr != nil {
		p.logger.Warning("Failed to check installation status: %v", lookupErr)
	} else if !installed {
		p.logger.Printf("AppImage %s is not installed, checking desktop entry\n", binaryName)
	}

	homeDir := os.Getenv("HOME")
	targets := []struct {
		label string
		path  string
	}{
		{"from GUI location", filepath.Join(homeDir, "Applications", binaryName)},
		{"from CLI location", filepath.Join(homeDir, ".local", "bin", binaryName)},
		{"desktop entry", filepath.Join(homeDir, ".local", "share", "applications", binaryName+".desktop")},
	}

	var failures []error
	removed, entryRemoved := false, false
	for i, target := range targets {
		if i < 2 && !installed && lookupErr == nil {
			continue
		}
		err := os.Remove(target.path)
		switch {
		case err == nil:
			if i < 2 {
				removed = true
			} else {
				entryRemoved = true
			}
		case errors.Is(err, fs.ErrNotExist):
		default:
			p.logger.Warning("Failed to remove %s: %v", target.label, err)
			failures = append(failures, err)
		}
	}

	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if !removed && lookupErr != nil {
		return fmt.Errorf("could not confirm removal: %w", lookupErr)
	}
	if removed || entryRemoved {
		p.logger.Success("AppImage %s removed successfully", binaryName)
	} else {
		p.logger.Printf("⚠️ AppImage %s not found\n", binaryName)
	}
	return nil
}

// handleList lists installed AppImages.
func (p *AppimagePlugin) handleList(ctx context.Context, _ *sdk.CommandContext, _ []AppimageItem, _ AppimageSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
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
	var names []string
	for _, item := range items {
		if item.BinaryName != "" {
			names = append(names, item.BinaryName)
			continue
		}
		names = append(names, item.effectiveValues()...)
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
	for _, binaryName := range names {
		installed, err := p.isAppImageInstalled(binaryName)
		if err != nil {
			return results, fmt.Errorf("failed to check whether AppImage %s is installed: %w", binaryName, err)
		}
		if installed {
			p.logger.Printf("AppImage %s is installed\n", binaryName)
			results = append(results, sdk.Result{Item: binaryName, Status: sdk.StatusInstalled})
		} else {
			results = append(results, sdk.Result{Item: binaryName, Status: sdk.StatusNotInstalled})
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
			if item.BinaryName != "" {
				names = append(names, item.BinaryName)
			} else {
				names = append(names, item.effectiveValues()...)
			}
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
		info, err := os.Stat(path)
		switch {
		case err == nil:
			if info.Mode()&0o111 != 0 {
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
