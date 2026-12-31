package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

func (i PipItem) requirementsFile() string {
	if i.Requirements != "" {
		return i.Requirements
	}
	for _, key := range []string{"requirements", "requirement", "r"} {
		if r, ok := i.Options[key].(string); ok && r != "" {
			return r
		}
	}
	return ""
}

func (i PipItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.requirementsFile() != "" {
		return nil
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
	if reqFile := i.requirementsFile(); reqFile != "" {
		return reqFile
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

func (s PipSettings) requirementsFile() string {
	if s.Requirements != "" {
		return s.Requirements
	}
	return s.Requirement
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
	user, err := sdk.InvokingUser()
	if err != nil {
		return nil, err
	}
	if user == nil || runsAsInvokingUser(user, req) {
		if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emit); handled || err != nil {
			return results, err
		}
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func (p *PipPlugin) checkAvailable(ctx context.Context) error {
	if !p.IsAvailable() && !addMiseShims("pip") {
		return fmt.Errorf("pip is not available on this system")
	}
	return skipBrokenMiseShim(ctx, "pip")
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
	targets, err := p.collectTargets(items, settings, true)
	if err != nil {
		return nil, err
	}
	if targets.empty() {
		return p.handleInstall(ctx, cc, items, settings)
	}

	if cc != nil && cc.Options.DryRun {
		return pipResults(items, targets.files, sdk.StatusPlanned, "install"), nil
	}
	if err := checkRequirementsFilesExist(targets.files); err != nil {
		return nil, err
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	userMode, upgradeMode := resolvePipInstallFlags(cc, items, settings)
	return p.installTargets(ctx, cc, items, targets, userMode, upgradeMode, true)
}

// handleInstall installs Python packages.
func (p *PipPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	targets, err := p.collectTargets(items, settings, true)
	if err != nil {
		return nil, err
	}
	if targets.empty() {
		if _, err := os.Stat("requirements.txt"); err == nil {
			p.logger.Printf("Found requirements.txt, installing from file...\n")
			targets.files = []string{"requirements.txt"}
		} else {
			return nil, fmt.Errorf("no packages specified and no requirements.txt found")
		}
	}

	if cc != nil && cc.Options.DryRun {
		return pipResults(items, targets.files, sdk.StatusPlanned, "install"), nil
	}
	if err := checkRequirementsFilesExist(targets.files); err != nil {
		return nil, err
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	if isVirtualEnvActive() {
		p.logger.Printf("Installing in virtual environment\n")
	} else {
		p.logger.Printf("Installing in system Python (consider using virtual environment)\n")
	}

	if len(targets.packages) > 0 {
		p.logger.Printf("Installing packages: %s\n", strings.Join(targets.packages, ", "))
	}
	if len(targets.files) > 0 {
		p.logger.Printf("Installing from requirements: %s\n", strings.Join(targets.files, ", "))
	}

	userMode, upgradeMode := resolvePipInstallFlags(cc, items, settings)
	return p.installTargets(ctx, cc, items, targets, userMode, upgradeMode, false)
}

// installTargets installs missing packages and requirements files in one pip
// invocation, reporting StatusAlreadyInstalled without changes for items that
// were already satisfied when upgradeMode is false.
func (p *PipPlugin) installTargets(ctx context.Context, cc *sdk.CommandContext, items []PipItem, targets pipTargets, userMode, upgradeMode, alwaysPassReqFiles bool) ([]sdk.Result, error) {
	useSudo := needsSudo(cc, userMode, "pip")
	if upgradeMode {
		cmdArgs := pipInstallArgs(userMode, true, targets.packages, targets.files)
		if err := execPip(ctx, cc, useSudo, cmdArgs...); err != nil {
			return nil, err
		}
		return pipResults(items, targets.files, sdk.StatusInstalled, "installed"), nil
	}

	installed, err := listInstalledPackages(ctx, useSudo, userMode)
	if err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return p.installSettingsFiles(ctx, cc, targets.files, installed, userMode, useSudo)
	}

	var pkgsToInstall []string
	var filesToInstall []string
	seenFiles := make(map[string]bool)
	addFile := func(f string) {
		key := filepath.Clean(f)
		if !seenFiles[key] {
			seenFiles[key] = true
			filesToInstall = append(filesToInstall, f)
		}
	}
	// Preserve any settings-level requirements file first (ahead of item files).
	itemFileSet := make(map[string]bool)
	for _, item := range items {
		if rf := item.requirementsFile(); rf != "" {
			itemFileSet[filepath.Clean(rf)] = true
		}
	}
	for _, f := range targets.files {
		if !itemFileSet[filepath.Clean(f)] {
			needed, _, err := p.requirementsMissing(ctx, f, installed)
			if err != nil {
				return nil, err
			}
			if alwaysPassReqFiles || needed {
				addFile(f)
			}
		}
	}

	itemChangesList := make([][]string, len(items))
	for idx, item := range items {
		for _, pkg := range item.effectivePackages() {
			satisfied, err := specifierSatisfied(ctx, installed, pkg)
			if err != nil {
				return nil, err
			}
			if !satisfied {
				pkgsToInstall = append(pkgsToInstall, pkg)
				itemChangesList[idx] = append(itemChangesList[idx], pkg)
			}
		}
		if reqFile := item.requirementsFile(); reqFile != "" {
			needed, missingSpecs, err := p.requirementsMissing(ctx, reqFile, installed)
			if err != nil {
				return nil, err
			}
			if alwaysPassReqFiles || needed {
				addFile(reqFile)
				if len(missingSpecs) > 0 {
					itemChangesList[idx] = append(itemChangesList[idx], missingSpecs...)
				} else {
					itemChangesList[idx] = append(itemChangesList[idx], reqFile)
				}
			}
		}
	}

	if len(pkgsToInstall) > 0 || len(filesToInstall) > 0 {
		cmdArgs := pipInstallArgs(userMode, false, pkgsToInstall, filesToInstall)
		if err := execPip(ctx, cc, useSudo, cmdArgs...); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for idx, item := range items {
		if len(itemChangesList[idx]) == 0 {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusAlreadyInstalled,
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusInstalled,
			Changes: pipChanges(itemChangesList[idx], "installed"),
		})
	}
	return results, nil
}

func (p *PipPlugin) installSettingsFiles(ctx context.Context, cc *sdk.CommandContext, files []string, installed map[string]string, userMode, useSudo bool) ([]sdk.Result, error) {
	var filesToInstall []string
	fileChanges := make([][]string, len(files))
	for idx, f := range files {
		needed, missingSpecs, err := p.requirementsMissing(ctx, f, installed)
		if err != nil {
			return nil, err
		}
		if needed {
			filesToInstall = append(filesToInstall, f)
			if len(missingSpecs) > 0 {
				fileChanges[idx] = missingSpecs
			} else {
				fileChanges[idx] = []string{f}
			}
		}
	}
	if len(filesToInstall) > 0 {
		cmdArgs := pipInstallArgs(userMode, false, nil, filesToInstall)
		if err := execPip(ctx, cc, useSudo, cmdArgs...); err != nil {
			return nil, err
		}
	}
	results := make([]sdk.Result, 0, len(files))
	for idx, f := range files {
		if len(fileChanges[idx]) == 0 {
			results = append(results, sdk.Result{Item: f, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		results = append(results, sdk.Result{
			Item:    f,
			Status:  sdk.StatusInstalled,
			Changes: pipChanges(fileChanges[idx], "installed"),
		})
	}
	return results, nil
}

func (p *PipPlugin) requirementsMissing(ctx context.Context, reqFile string, installed map[string]string) (bool, []string, error) {
	specs, unresolved, err := p.parseRequirementsFile(reqFile)
	if err != nil {
		return false, nil, err
	}
	var missing []string
	for _, spec := range specs {
		satisfied, err := specifierSatisfied(ctx, installed, spec)
		if err != nil {
			return false, nil, err
		}
		if !satisfied {
			missing = append(missing, spec)
		}
	}
	if unresolved || len(specs) == 0 {
		return true, missing, nil
	}
	return len(missing) > 0, missing, nil
}

// handleUninstall removes Python packages.
func (p *PipPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Only the items' own files: one in the settings applies to every request,
	// and removing one app must not remove everything that file lists.
	targets, err := p.collectTargets(items, PipSettings{}, true)
	if err != nil {
		return nil, err
	}
	if targets.empty() {
		return nil, fmt.Errorf("no packages specified")
	}

	if cc != nil && cc.Options.DryRun {
		return pipResults(items, targets.files, sdk.StatusPlanned, "remove"), nil
	}
	if err := checkRequirementsFilesExist(targets.files); err != nil {
		return nil, err
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	useSudo := needsSudo(cc, userMode, "pip")
	installed, err := listInstalledPackages(ctx, useSudo, userMode)
	if err != nil {
		return nil, err
	}

	var pkgsToRemove []string
	var filesToRemove []string
	seenFiles := make(map[string]bool)
	itemRemoved := make([][]string, len(items))
	itemUnresolved := make([]bool, len(items))
	anyUnresolved := false

	for idx, item := range items {
		seenItemNorm := make(map[string]bool)
		for _, pkg := range item.effectivePackages() {
			norm := normalizePackageName(pkg)
			if _, ok := installed[norm]; !ok {
				continue
			}
			pkgsToRemove = append(pkgsToRemove, pkg)
			if !seenItemNorm[norm] {
				seenItemNorm[norm] = true
				itemRemoved[idx] = append(itemRemoved[idx], pkg)
			}
		}
		if reqFile := item.requirementsFile(); reqFile != "" {
			specs, unresolved, err := p.parseRequirementsFile(reqFile)
			if err != nil {
				return nil, err
			}
			reqPresent := false
			for _, spec := range specs {
				norm := normalizePackageName(spec)
				if _, ok := installed[norm]; !ok {
					continue
				}
				reqPresent = true
				if !seenItemNorm[norm] {
					seenItemNorm[norm] = true
					itemRemoved[idx] = append(itemRemoved[idx], extractPackageName(spec))
				}
			}
			if unresolved {
				itemUnresolved[idx] = true
				anyUnresolved = true
			}
			if reqPresent || unresolved {
				key := filepath.Clean(reqFile)
				if !seenFiles[key] {
					seenFiles[key] = true
					filesToRemove = append(filesToRemove, reqFile)
				}
			}
		}
	}

	if len(pkgsToRemove) == 0 && len(filesToRemove) == 0 {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusNotInstalled,
			})
		}
		return results, nil
	}

	if isVirtualEnvActive() {
		p.logger.Printf("Removing from virtual environment\n")
	} else {
		p.logger.Printf("Removing from system Python\n")
	}

	if len(pkgsToRemove) > 0 {
		p.logger.Printf("Removing packages: %s\n", strings.Join(pkgsToRemove, ", "))
	}
	if len(filesToRemove) > 0 {
		p.logger.Printf("Removing from requirements: %s\n", strings.Join(filesToRemove, ", "))
	}

	cmdArgs := appendPipTargets([]string{"uninstall", "-y"}, pkgsToRemove, filesToRemove)
	if err := execPip(ctx, cc, useSudo, cmdArgs...); err != nil {
		return nil, err
	}

	if anyUnresolved {
		after, err := listInstalledPackages(ctx, useSudo, userMode)
		if err != nil {
			return nil, fmt.Errorf("removed requirements but failed to verify installed packages: %w", err)
		}
		knownRemoved := make(map[string]bool)
		for _, removed := range itemRemoved {
			for _, pkg := range removed {
				knownRemoved[normalizePackageName(pkg)] = true
			}
		}
		var diffRemoved []string
		for norm := range installed {
			if _, stillThere := after[norm]; !stillThere && !knownRemoved[norm] {
				diffRemoved = append(diffRemoved, norm)
			}
		}
		slices.Sort(diffRemoved)
		for idx := range items {
			if itemUnresolved[idx] {
				itemRemoved[idx] = append(itemRemoved[idx], diffRemoved...)
			}
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for idx, item := range items {
		if len(itemRemoved[idx]) == 0 {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusNotInstalled,
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusRemoved,
			Changes: pipChanges(itemRemoved[idx], "removed"),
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

	targets, err := p.collectTargets(items, PipSettings{}, false)
	if err != nil {
		return nil, err
	}

	if cc != nil && cc.Options.DryRun {
		if len(items) == 0 {
			return []sdk.Result{{Item: "pip", Status: sdk.StatusPlanned}}, nil
		}
		return pipResults(items, targets.files, sdk.StatusPlanned, "upgrade"), nil
	}
	if err := checkRequirementsFilesExist(targets.files); err != nil {
		return nil, err
	}
	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	useSudo := needsSudo(cc, userMode, "pip")

	if !settings.All && !targets.empty() {
		return p.upgradeNamedTargets(ctx, cc, items, userMode, useSudo)
	}

	p.logger.Printf("Updating pip...\n")
	pipResult := sdk.Result{Item: "pip", Status: sdk.StatusUpgraded}
	pipErr := execPip(ctx, cc, useSudo, "install", "--upgrade", "pip")
	if pipErr != nil {
		pipErr = fmt.Errorf("failed to update pip: %w", pipErr)
		pipResult.Status, pipResult.Error = sdk.StatusFailed, pipErr.Error()
	}

	if settings.All {
		p.logger.Printf("Updating all installed packages...\n")
		results, err := p.updateAllPackages(ctx, cc, useSudo)
		return append([]sdk.Result{pipResult}, results...), errors.Join(pipErr, err)
	}

	if pipErr != nil {
		return []sdk.Result{pipResult}, pipErr
	}
	p.logger.Printf("Pip updated. Use --all flag to update all installed packages.\n")
	return []sdk.Result{pipResult}, nil
}

// upgradeNamedTargets upgrades only targets that are currently installed in the
// matching scope/interpreter so upgrading a missing package neither installs it
// nor falsely claims it was upgraded.
func (p *PipPlugin) upgradeNamedTargets(ctx context.Context, cc *sdk.CommandContext, items []PipItem, userMode, useSudo bool) ([]sdk.Result, error) {
	installed, err := listInstalledPackages(ctx, useSudo, userMode)
	if err != nil {
		return nil, err
	}

	var pkgsToUpgrade []string
	var filesToUpgrade []string
	seenFiles := make(map[string]bool)
	itemUpgraded := make([][]string, len(items))

	for idx, item := range items {
		seenItemNorm := make(map[string]bool)
		for _, pkg := range item.effectivePackages() {
			norm := normalizePackageName(pkg)
			if _, ok := installed[norm]; !ok {
				continue
			}
			pkgsToUpgrade = append(pkgsToUpgrade, pkg)
			if !seenItemNorm[norm] {
				seenItemNorm[norm] = true
				itemUpgraded[idx] = append(itemUpgraded[idx], pkg)
			}
		}
		if reqFile := item.requirementsFile(); reqFile != "" {
			specs, unresolved, err := p.parseRequirementsFile(reqFile)
			if err != nil {
				return nil, err
			}
			if unresolved {
				return nil, fmt.Errorf("cannot determine whether entries in %s are installed before upgrading", reqFile)
			}
			var presentSpecs []string
			for _, spec := range specs {
				norm := normalizePackageName(spec)
				if _, ok := installed[norm]; !ok {
					continue
				}
				presentSpecs = append(presentSpecs, spec)
				if !seenItemNorm[norm] {
					seenItemNorm[norm] = true
					itemUpgraded[idx] = append(itemUpgraded[idx], extractPackageName(spec))
				}
			}
			if len(presentSpecs) > 0 {
				if len(presentSpecs) == len(specs) {
					key := filepath.Clean(reqFile)
					if !seenFiles[key] {
						seenFiles[key] = true
						filesToUpgrade = append(filesToUpgrade, reqFile)
					}
				} else {
					pkgsToUpgrade = append(pkgsToUpgrade, presentSpecs...)
				}
			}
		}
	}

	if len(pkgsToUpgrade) == 0 && len(filesToUpgrade) == 0 {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusNotInstalled,
			})
		}
		return results, nil
	}

	p.logger.Printf("Updating pip...\n")
	if pipErr := execPip(ctx, cc, useSudo, "install", "--upgrade", "pip"); pipErr != nil {
		p.logger.Warning("failed to update pip: %v", pipErr)
	}

	if len(pkgsToUpgrade) > 0 {
		p.logger.Printf("Updating packages: %s\n", strings.Join(pkgsToUpgrade, ", "))
	}
	if len(filesToUpgrade) > 0 {
		p.logger.Printf("Updating from requirements: %s\n", strings.Join(filesToUpgrade, ", "))
	}
	upgradeUser := userMode && !useSudo && !isVirtualEnvActive() && !usesMise("pip")
	cmdArgs := pipInstallArgs(upgradeUser, true, pkgsToUpgrade, filesToUpgrade)
	if err := execPip(ctx, cc, useSudo, cmdArgs...); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for idx, item := range items {
		if len(itemUpgraded[idx]) == 0 {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusNotInstalled,
			})
			continue
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  sdk.StatusUpgraded,
			Changes: pipChanges(itemUpgraded[idx], "upgraded"),
		})
	}
	return results, nil
}

// handleSearch searches for Python packages.
func (p *PipPlugin) handleSearch(ctx context.Context, _ *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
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
func (p *PipPlugin) handleList(ctx context.Context, _ *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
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

	if isVirtualEnvActive() {
		p.logger.Printf("Virtual environment active\n")
	} else {
		p.logger.Printf("System Python packages\n")
	}

	if err := sdk.ExecCommandWithContext(ctx, false, "pip", cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "pip", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks if packages are installed, returning per-item results.
// A requirements file it cannot check fails only its own item.
func (p *PipPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []PipItem, _ PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no package specified")
	}
	if _, err := p.collectTargets(items, PipSettings{}, true); err != nil {
		return nil, err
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
		if reqFile := item.requirementsFile(); reqFile != "" && allInstalled {
			installed, err := p.isRequirementsInstalled(ctx, reqFile)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return results, ctxErr
			}
			if err != nil {
				results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusFailed, Error: err.Error()})
				continue
			}
			allInstalled = installed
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

// isPackageInstalled looks the package up by name, because pip show does not
// take a version or extras, and then compares the version.
func (p *PipPlugin) isPackageInstalled(ctx context.Context, specifier string) (bool, error) {
	packageName, operator, version := splitSpecifier(specifier)
	output, err := sdk.NewCommandContext(ctx, "pip", "show", packageName).CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.Contains(string(output), "Package(s) not found:") {
			return false, nil
		}
		return false, fmt.Errorf("failed to check whether %s is installed: %w: %s", packageName, err, strings.TrimSpace(string(output)))
	}
	if operator != "" {
		installed, err := installedVersion(string(output))
		if err != nil {
			return false, fmt.Errorf("failed to check whether %s is installed: %w", specifier, err)
		}
		if !satisfies(installed, operator, version) {
			return false, nil
		}
	}
	if !strings.Contains(specifier, "[") {
		return true, nil
	}
	// pip does not record extras, so ask whether their packages are there. An
	// older pip can't tell. Then pip runs again, which is safe.
	installed, err := isSatisfied(ctx, specifier, specifier)
	if errors.Is(err, errOldPip) {
		return false, nil
	}
	return installed, err
}

func installedVersion(output string) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		if version, ok := strings.CutPrefix(line, "Version:"); ok {
			return strings.TrimSpace(version), nil
		}
	}
	return "", errors.New("pip show printed no version")
}

func (p *PipPlugin) handleDescribe(_ context.Context, cc *sdk.CommandContext, targetCommand string, items []PipItem, settings PipSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-pip",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	tool := "pip"
	if targetCommand == "create-venv" {
		tool = "python3"
	}
	scope := sdk.ScopeUser
	if needsSudo(cc, userMode, tool) {
		scope = sdk.ScopeSystem
	}

	switch targetCommand {
	case sdk.CommandEnsureInstalled, sdk.CommandInstall:
		targets, err := p.collectTargets(items, settings, false)
		if err != nil {
			return sdk.Description{}, err
		}
		desc.Actions = appendDescribeActions(desc.Actions, targets, scope,
			"Install Python package %s via pip",
			"Install Python packages from %s",
		)
		return desc, nil
	case sdk.CommandUninstall:
		targets, err := p.collectTargets(items, PipSettings{}, false)
		if err != nil {
			return sdk.Description{}, err
		}
		desc.Actions = appendDescribeActions(desc.Actions, targets, scope,
			"Uninstall Python package %s via pip",
			"Uninstall Python packages from %s",
		)
		return desc, nil
	case sdk.CommandUpgrade, "update":
		targets, err := p.collectTargets(items, PipSettings{}, false)
		if err != nil {
			return sdk.Description{}, err
		}
		if targets.empty() {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionPackage,
				Target: "pip",
				Scope:  scope,
				Detail: "Upgrade pip and Python packages",
			})
			return desc, nil
		}
		desc.Actions = appendDescribeActions(desc.Actions, targets, scope,
			"Upgrade Python package %s via pip",
			"Upgrade Python packages from %s",
		)
		return desc, nil
	case "create-venv":
		venvName, err := resolveVenvName(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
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

// updateAllPackages updates every outdated package except pip, which the caller
// updated already, and returns one result for each.
func (p *PipPlugin) updateAllPackages(ctx context.Context, cc *sdk.CommandContext, useSudo bool) ([]sdk.Result, error) {
	// pip refuses --outdated with the freeze format since 22.3.
	output, err := pipOutput(ctx, useSudo, "list", "--outdated", "--format=json")
	if err != nil {
		return nil, fmt.Errorf("failed to get outdated packages: %w", err)
	}
	var outdated []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(output), &outdated); err != nil {
		return nil, fmt.Errorf("failed to read outdated packages: %w", err)
	}

	var results []sdk.Result
	var failures []error
	for _, pkg := range outdated {
		if pkg.Name == "pip" {
			continue
		}
		p.logger.Printf("Updating %s...\n", pkg.Name)
		result := sdk.Result{Item: pkg.Name, Status: sdk.StatusUpgraded}
		if err := execPip(ctx, cc, useSudo, "install", "--upgrade", pkg.Name); err != nil {
			err = fmt.Errorf("failed to update %s: %w", pkg.Name, err)
			failures = append(failures, err)
			result.Status, result.Error = sdk.StatusFailed, err.Error()
		}
		results = append(results, result)
		if err := ctx.Err(); err != nil {
			return results, errors.Join(append(failures, err)...)
		}
	}
	if len(outdated) == 0 {
		p.logger.Printf("All packages are up to date\n")
	}
	return results, errors.Join(failures...)
}

// pipOutput reads pip's output with the privilege of the change it prepares.
// With sudo, pip does not see the packages in the user's own site-packages.
func pipOutput(ctx context.Context, useSudo bool, args ...string) (string, error) {
	if !useSudo {
		return sdk.ExecCommandOutputWithContext(ctx, "pip", args...)
	}
	var stdout bytes.Buffer
	request := sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Name: "pip", Args: args}
	err := sdk.RunOperation(ctx, request, sdk.OperationIO{Stdin: os.Stdin, Stdout: &stdout, Stderr: os.Stderr})
	return stdout.String(), err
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
