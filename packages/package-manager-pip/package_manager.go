package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// PipItem is the per-item payload accepted by the Pip plugin.
type PipItem struct {
	sdk.PackagesItem
	Requirements string `json:"requirements,omitempty"`
	File         string `json:"file,omitempty"`
	Name         string `json:"name,omitempty"`
	Query        string `json:"query,omitempty"`
	User         bool   `json:"user,omitempty"`
	Upgrade      bool   `json:"upgrade,omitempty"`
}

func (i PipItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i PipItem) searchTerms() []string {
	if query := strings.TrimSpace(i.Query); query != "" {
		return []string{query}
	}
	var terms []string
	for _, pkg := range i.effectivePackages() {
		if pkg = strings.TrimSpace(pkg); pkg != "" {
			terms = append(terms, pkg)
		}
	}
	return terms
}

func (i PipItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	if i.Requirements != "" {
		return i.Requirements
	}
	if i.File != "" {
		return i.File
	}
	if i.Name != "" {
		return i.Name
	}
	return i.Query
}

// PipSettings holds provider-wide settings for Pip commands.
type PipSettings struct {
	User         bool   `json:"user,omitempty"`
	System       bool   `json:"system,omitempty"`
	Requirements string `json:"requirements,omitempty"`
	Requirement  string `json:"requirement,omitempty"`
	Upgrade      bool   `json:"upgrade,omitempty"`
	Yes          bool   `json:"yes,omitempty"`
	All          bool   `json:"all,omitempty"`
	Outdated     bool   `json:"outdated,omitempty"`
	Format       string `json:"format,omitempty"`
	Name         string `json:"name,omitempty"`
	File         string `json:"file,omitempty"`
	Query        string `json:"query,omitempty"`
}

func (p *PipPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[PipItem, PipSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.Handle("update", p.handleUpdate)
	prov.Handle("search", p.handleSearch)
	prov.Handle("create-venv", p.handleCreateVenv)
	prov.Handle("freeze", p.handleFreeze)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *PipPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *PipPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func (p *PipPlugin) checkAvailable(ctx context.Context) error {
	if !p.IsAvailable() {
		return fmt.Errorf("pip is not available on this system")
	}
	return skipBrokenMiseShim(ctx, "pip")
}

func (p *PipPlugin) resolveRequirementsFile(items []PipItem, settings PipSettings) string {
	if settings.Requirements != "" {
		return settings.Requirements
	}
	if settings.Requirement != "" {
		return settings.Requirement
	}
	for _, item := range items {
		if item.Requirements != "" {
			return item.Requirements
		}
		if r, ok := item.Options["requirements"].(string); ok && r != "" {
			return r
		}
		if r, ok := item.Options["requirement"].(string); ok && r != "" {
			return r
		}
		if r, ok := item.Options["r"].(string); ok && r != "" {
			return r
		}
	}
	return ""
}

func resolvePipInstallFlags(cc *sdk.CommandContext, items []PipItem, settings PipSettings) (userMode, upgradeMode bool) {
	userMode = settings.User || (cc != nil && cc.Options.Scope == "user")
	upgradeMode = settings.Upgrade
	for _, item := range items {
		if item.User {
			userMode = true
		}
		if b, ok := item.Options["user"].(bool); ok && b {
			userMode = true
		}
		if item.Upgrade {
			upgradeMode = true
		}
		if b, ok := item.Options["upgrade"].(bool); ok && b {
			upgradeMode = true
		}
	}
	if settings.System || (cc != nil && cc.Options.Scope == "system") {
		userMode = false
	}
	return userMode, upgradeMode
}

// handleEnsureInstalled installs any requested Python packages that are not already installed.
func (p *PipPlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reqFile := p.resolveRequirementsFile(items, settings); reqFile != "" {
		return p.installFromRequirements(ctx, cc, reqFile, items, settings)
	}
	if len(items) == 0 {
		return p.handleInstall(ctx, cc, items, settings)
	}

	var allPkgs []string
	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := p.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name: %w", err)
			}
		}
		allPkgs = append(allPkgs, pkgs...)
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: pipChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	userMode, upgradeMode := resolvePipInstallFlags(cc, items, settings)
	var toInstall []string
	itemMissing := make([]bool, len(items))
	for idx, item := range items {
		for _, pkg := range item.effectivePackages() {
			installed, err := p.isPackageInstalled(ctx, pkg)
			if err != nil {
				return nil, err
			}
			if !installed || upgradeMode {
				toInstall = append(toInstall, pkg)
				itemMissing[idx] = true
			}
		}
	}

	if len(toInstall) > 0 {
		cmdArgs := []string{"install"}
		if userMode {
			cmdArgs = append(cmdArgs, "--user")
		}
		if upgradeMode {
			cmdArgs = append(cmdArgs, "--upgrade")
		}
		cmdArgs = append(cmdArgs, toInstall...)
		if err := execPip(ctx, cc, !userMode, cmdArgs...); err != nil {
			return nil, err
		}
	}

	_ = allPkgs
	results := make([]sdk.Result, 0, len(items))
	for idx, item := range items {
		if !itemMissing[idx] {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusAlreadyInstalled,
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: pipChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

// handleInstall installs Python packages.
func (p *PipPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if reqFile := p.resolveRequirementsFile(items, settings); reqFile != "" {
		return p.installFromRequirements(ctx, cc, reqFile, items, settings)
	}

	if len(items) == 0 {
		if _, err := os.Stat("requirements.txt"); err == nil {
			p.logger.Printf("Found requirements.txt, installing from file...\n")
			return p.installFromRequirements(ctx, cc, "requirements.txt", items, settings)
		}
		return nil, fmt.Errorf("no packages specified and no requirements.txt found")
	}

	var pkgs []string
	for _, item := range items {
		itemPkgs := item.effectivePackages()
		if len(itemPkgs) == 0 {
			return nil, fmt.Errorf("no packages specified and no requirements.txt found")
		}
		for _, pkg := range itemPkgs {
			if err := p.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name: %w", err)
			}
		}
		pkgs = append(pkgs, itemPkgs...)
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: pipChanges(item.effectivePackages(), "install"),
			})
		}
		return results, nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	if p.isVirtualEnvActive(ctx) {
		p.logger.Printf("Installing in virtual environment\n")
	} else {
		p.logger.Printf("Installing in system Python (consider using virtual environment)\n")
	}

	p.logger.Printf("Installing packages: %s\n", strings.Join(pkgs, ", "))

	userMode, upgradeMode := resolvePipInstallFlags(cc, items, settings)
	cmdArgs := []string{"install"}
	if userMode {
		cmdArgs = append(cmdArgs, "--user")
	}
	if upgradeMode {
		cmdArgs = append(cmdArgs, "--upgrade")
	}
	cmdArgs = append(cmdArgs, pkgs...)

	if err := execPip(ctx, cc, !userMode, cmdArgs...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: pipChanges(item.effectivePackages(), "installed"),
		})
	}
	return results, nil
}

// handleUninstall removes Python packages.
func (p *PipPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no packages specified")
	}

	var pkgs []string
	for _, item := range items {
		itemPkgs := item.effectivePackages()
		if len(itemPkgs) == 0 {
			return nil, fmt.Errorf("no packages specified")
		}
		for _, pkg := range itemPkgs {
			if err := p.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name: %w", err)
			}
		}
		pkgs = append(pkgs, itemPkgs...)
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: pipChanges(item.effectivePackages(), "remove"),
			})
		}
		return results, nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	if p.isVirtualEnvActive(ctx) {
		p.logger.Printf("Removing from virtual environment\n")
	} else {
		p.logger.Printf("Removing from system Python\n")
	}

	p.logger.Printf("Removing packages: %s\n", strings.Join(pkgs, ", "))

	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	cmdArgs := append([]string{"uninstall", "-y"}, pkgs...)
	if err := execPip(ctx, cc, !userMode, cmdArgs...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: pipChanges(item.effectivePackages(), "removed"),
		})
	}
	return results, nil
}

// handleUpdate updates pip and Python packages.
func (p *PipPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	return p.handleUpgrade(ctx, cc, items, settings)
}

// handleUpgrade upgrades pip and optionally specified or all Python packages.
func (p *PipPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var pkgs []string
	for _, item := range items {
		for _, pkg := range item.effectivePackages() {
			if err := p.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name: %w", err)
			}
			pkgs = append(pkgs, pkg)
		}
	}

	if cc != nil && cc.Options.DryRun {
		if len(items) == 0 {
			return []sdk.Result{{Item: "pip", Status: sdk.StatusPlanned}}, nil
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusPlanned,
				Changes: pipChanges(item.effectivePackages(), "upgrade"),
			})
		}
		return results, nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	p.logger.Printf("Updating pip...\n")
	if err := execPip(ctx, cc, !userMode, "install", "--upgrade", "pip"); err != nil {
		p.logger.Warning("Failed to update pip: %v", err)
	}

	if settings.All {
		p.logger.Printf("Updating all installed packages...\n")
		if err := p.updateAllPackages(ctx, cc, !userMode); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: "pip", Status: sdk.StatusUpgraded}}, nil
	}

	if len(pkgs) > 0 {
		p.logger.Printf("Updating packages: %s\n", strings.Join(pkgs, ", "))
		cmdArgs := append([]string{"install", "--upgrade"}, pkgs...)
		if err := execPip(ctx, cc, !userMode, cmdArgs...); err != nil {
			return nil, err
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:    item.itemID(),
				Status:  sdk.StatusUpgraded,
				Changes: pipChanges(item.effectivePackages(), "upgraded"),
			})
		}
		return results, nil
	}

	p.logger.Printf("Pip updated. Use --all flag to update all installed packages.\n")
	return []sdk.Result{{Item: "pip", Status: sdk.StatusUpgraded}}, nil
}

// handleSearch searches for Python packages.
func (p *PipPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var terms []string
	if strings.TrimSpace(settings.Query) != "" {
		terms = append(terms, strings.TrimSpace(settings.Query))
	}
	for _, item := range items {
		terms = append(terms, item.searchTerms()...)
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("no search term specified")
	}

	searchTerm := strings.Join(terms, " ")
	if err := p.validateSearchTerm(searchTerm); err != nil {
		return nil, fmt.Errorf("invalid search term: %w", err)
	}
	if cc != nil && cc.Options.DryRun {
		return cc.ItemResults("pip", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	p.logger.Printf("Searching for: %s\n", searchTerm)
	p.logger.Printf("Note: pip search is no longer available. Try searching at https://pypi.org/search/?q=%s\n", strings.ReplaceAll(searchTerm, " ", "+"))

	// pip index versions looks up one exact package name at a time.
	var failures []error
	var results []sdk.Result
	lookUp := func(id string, terms []string) {
		result := sdk.Result{Item: id, Status: sdk.StatusInstalled}
		for _, term := range terms {
			if err := sdk.ExecCommandWithContext(ctx, false, "pip", "index", "versions", term); err != nil {
				p.logger.Printf("Search online at: https://pypi.org/search/?q=%s\n", strings.ReplaceAll(term, " ", "+"))
				err = fmt.Errorf("failed to look up %s: %w", term, err)
				failures = append(failures, err)
				result.Status, result.Error = sdk.StatusFailed, err.Error()
			}
		}
		results = append(results, result)
	}
	if query := strings.TrimSpace(settings.Query); query != "" {
		lookUp(query, []string{query})
	}
	for _, item := range items {
		// Without a term there is no lookup, and so no result to claim.
		if itemTerms := item.searchTerms(); len(itemTerms) > 0 {
			lookUp(item.itemID(), itemTerms)
		}
	}
	return results, errors.Join(failures...)
}

// handleList lists installed Python packages.
func (p *PipPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, _ []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return cc.ItemResults("pip", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	cmdArgs := []string{"list"}
	if settings.Outdated {
		cmdArgs = append(cmdArgs, "--outdated")
	}
	switch settings.Format {
	case "columns", "freeze", "json":
		cmdArgs = append(cmdArgs, "--format", settings.Format)
	}

	if p.isVirtualEnvActive(ctx) {
		p.logger.Printf("Virtual environment active\n")
	} else {
		p.logger.Printf("System Python packages\n")
	}

	if err := sdk.ExecCommandWithContext(ctx, false, "pip", cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "pip", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks if packages are installed, returning per-item results with exit 0.
func (p *PipPlugin) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []PipItem, _ PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no package specified")
	}

	for _, item := range items {
		pkgs := item.effectivePackages()
		if len(pkgs) == 0 {
			return nil, fmt.Errorf("no package specified")
		}
		for _, pkg := range pkgs {
			if err := p.validatePackageName(pkg); err != nil {
				return nil, fmt.Errorf("invalid package name: %w", err)
			}
		}
	}

	if cc != nil && cc.Options.DryRun {
		return cc.ItemResults("pip", sdk.Result{Status: sdk.StatusPlanned}), nil
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		for _, pkg := range item.effectivePackages() {
			installed, err := p.isPackageInstalled(ctx, pkg)
			if err != nil {
				return results, err
			}
			if installed {
				p.logger.Printf("Package %s is installed\n", pkg)
			} else {
				allInstalled = false
			}
		}
		status := sdk.StatusInstalled
		if !allInstalled {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}

func (p *PipPlugin) isPackageInstalled(ctx context.Context, packageName string) (bool, error) {
	output, err := exec.CommandContext(ctx, "pip", "show", packageName).CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.Contains(string(output), "Package(s) not found:") {
			return false, nil
		}
		return false, fmt.Errorf("failed to check whether %s is installed: %w: %s", packageName, err, strings.TrimSpace(string(output)))
	}
	return true, nil
}

func (p *PipPlugin) handleDescribe(_ context.Context, cc *sdk.CommandContext, targetCommand string, items []PipItem, settings PipSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-pip",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	scope := sdk.ScopeSystem
	if userMode {
		scope = sdk.ScopeUser
	}

	switch targetCommand {
	case sdk.CommandEnsureInstalled, sdk.CommandInstall:
		if reqFile := p.resolveRequirementsFile(items, settings); reqFile != "" {
			if err := p.validateFilePath(reqFile); err != nil {
				return sdk.Description{}, fmt.Errorf("invalid requirements file path: %w", err)
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: reqFile,
				Scope:  scope,
				Detail: fmt.Sprintf("Install Python packages from %s", reqFile),
			})
			return desc, nil
		}
		for _, item := range items {
			for _, pkg := range item.effectivePackages() {
				if err := p.validatePackageName(pkg); err != nil {
					return sdk.Description{}, fmt.Errorf("invalid package name: %w", err)
				}
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  scope,
					Detail: fmt.Sprintf("Install Python package %s via pip", pkg),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		for _, item := range items {
			for _, pkg := range item.effectivePackages() {
				if err := p.validatePackageName(pkg); err != nil {
					return sdk.Description{}, fmt.Errorf("invalid package name: %w", err)
				}
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  scope,
					Detail: fmt.Sprintf("Uninstall Python package %s via pip", pkg),
				})
			}
		}
		return desc, nil
	case sdk.CommandUpgrade, "update":
		if len(items) == 0 {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "pip",
				Scope:  scope,
				Detail: "Upgrade pip and Python packages",
			})
			return desc, nil
		}
		for _, item := range items {
			for _, pkg := range item.effectivePackages() {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: pkg,
					Scope:  scope,
					Detail: fmt.Sprintf("Upgrade Python package %s via pip", pkg),
				})
			}
		}
		return desc, nil
	case "create-venv":
		venvName := resolveVenvName(items, settings)
		if err := p.validateVenvName(venvName); err != nil {
			return sdk.Description{}, fmt.Errorf("invalid virtual environment name: %w", err)
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: venvName,
			Scope:  scope,
			Detail: fmt.Sprintf("Create Python virtual environment %s", venvName),
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

// updateAllPackages updates all installed packages.
func (p *PipPlugin) updateAllPackages(ctx context.Context, cc *sdk.CommandContext, useSudo bool) error {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "pip", "list", "--outdated", "--format=freeze")
	if err != nil {
		return fmt.Errorf("failed to get outdated packages: %w", err)
	}

	if strings.TrimSpace(output) == "" {
		p.logger.Printf("All packages are up to date\n")
		return nil
	}

	lines := strings.Split(output, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if parts := strings.Split(line, "=="); len(parts) >= 1 {
			packageName := parts[0]
			p.logger.Printf("Updating %s...\n", packageName)
			if err := execPip(ctx, cc, useSudo, "install", "--upgrade", packageName); err != nil {
				p.logger.Warning("Failed to update %s: %v", packageName, err)
			}
		}
	}

	p.logger.Success("Package updates completed")
	return nil
}

func execPip(ctx context.Context, cc *sdk.CommandContext, useSudo bool, args ...string) error {
	if (cc != nil && cc.Options.Unattended) || sdk.Unattended() {
		args = append([]string{"--no-input"}, args...)
	}
	return sdk.ExecCommandWithContext(ctx, useSudo, "pip", args...)
}

func pipChanges(pkgs []string, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(pkgs))
	for _, pkg := range pkgs {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   pkg,
		})
	}
	return changes
}
