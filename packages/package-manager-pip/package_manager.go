package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	var toInstall []string
	for _, item := range items {
		for _, pkg := range item.effectivePackages() {
			installed, err := p.isPackageInstalled(ctx, pkg)
			if err != nil {
				return nil, err
			}
			if !installed || upgradeMode {
				toInstall = append(toInstall, pkg)
			}
		}
	}

	if len(toInstall) == 0 && len(targets.files) == 0 {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusAlreadyInstalled,
			})
		}
		return results, nil
	}

	useSudo := needsSudo(cc, userMode, "pip")
	cmdArgs := pipInstallArgs(userMode, upgradeMode, toInstall, targets.files)
	before, after, err := runPipWithSnapshot(ctx, cc, useSudo, cmdArgs...)
	if err != nil {
		return nil, err
	}
	return diffPipResults("install", items, targets.files, before, after), nil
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
	useSudo := needsSudo(cc, userMode, "pip")
	cmdArgs := pipInstallArgs(userMode, upgradeMode, targets.packages, targets.files)
	before, after, err := runPipWithSnapshot(ctx, cc, useSudo, cmdArgs...)
	if err != nil {
		return nil, err
	}
	return diffPipResults("install", items, targets.files, before, after), nil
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

	if isVirtualEnvActive() {
		p.logger.Printf("Removing from virtual environment\n")
	} else {
		p.logger.Printf("Removing from system Python\n")
	}

	if len(targets.packages) > 0 {
		p.logger.Printf("Removing packages: %s\n", strings.Join(targets.packages, ", "))
	}
	if len(targets.files) > 0 {
		p.logger.Printf("Removing from requirements: %s\n", strings.Join(targets.files, ", "))
	}

	userMode, _ := resolvePipInstallFlags(cc, items, settings)
	useSudo := needsSudo(cc, userMode, "pip")
	cmdArgs := appendPipTargets([]string{"uninstall", "-y"}, targets.packages, targets.files)
	before, after, err := runPipWithSnapshot(ctx, cc, useSudo, cmdArgs...)
	if err != nil {
		return nil, err
	}
	return diffPipResults("uninstall", items, targets.files, before, after), nil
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

	before, err := listInstalledPackages(ctx, useSudo)
	if err != nil {
		return nil, fmt.Errorf("failed to list installed packages before pip upgrade: %w", err)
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
		results, checkErr := checkUpgrades(ctx, useSudo, append([]sdk.Result{pipResult}, results...), before)
		return results, errors.Join(pipErr, err, checkErr)
	}

	if !targets.empty() {
		if pipErr != nil {
			p.logger.Warning("%v", pipErr)
		}
		if len(targets.packages) > 0 {
			p.logger.Printf("Updating packages: %s\n", strings.Join(targets.packages, ", "))
		}
		if len(targets.files) > 0 {
			p.logger.Printf("Updating from requirements: %s\n", strings.Join(targets.files, ", "))
		}
		cmdArgs := appendPipTargets([]string{"install", "--upgrade"}, targets.packages, targets.files)
		if err := execPip(ctx, cc, useSudo, cmdArgs...); err != nil {
			return nil, err
		}
		after, err := listInstalledPackages(ctx, useSudo)
		if err != nil {
			return nil, fmt.Errorf("pip upgrade ran, but installed packages could not be checked: %w", err)
		}
		return diffPipResults("upgrade", items, targets.files, before, after), nil
	}

	results, checkErr := checkUpgrades(ctx, useSudo, []sdk.Result{pipResult}, before)
	if err := errors.Join(pipErr, checkErr); err != nil {
		return results, err
	}
	if results[0].Status == sdk.StatusAlreadyInstalled {
		p.logger.Printf("Pip is up to date. Use --all flag to update all installed packages.\n")
	} else {
		p.logger.Printf("Pip updated. Use --all flag to update all installed packages.\n")
	}
	return results, nil
}

// checkUpgrades corrects results that claim an upgrade: pip also succeeds when
// it changes nothing. It adds a result for each other package that changed, such
// as a new dependency.
func checkUpgrades(ctx context.Context, useSudo bool, results []sdk.Result, before map[string]installedPackage) ([]sdk.Result, error) {
	if !slices.ContainsFunc(results, func(r sdk.Result) bool { return r.Status == sdk.StatusUpgraded }) {
		return results, nil
	}
	after, err := listInstalledPackages(ctx, useSudo)
	if err != nil {
		err = fmt.Errorf("pip upgrade ran, but installed packages could not be checked: %w", err)
	}
	named := make(map[string]bool, len(results))
	for i, result := range results {
		named[normalizePackageName(result.Item)] = true
		if result.Status != sdk.StatusUpgraded {
			continue
		}
		if err != nil {
			results[i].Status, results[i].Error = sdk.StatusFailed, err.Error()
			continue
		}
		if change, ok := packageDiffChange("upgrade", result.Item, before, after); ok {
			results[i].Changes = []sdk.Change{change}
		} else {
			results[i].Status = sdk.StatusAlreadyInstalled
		}
	}
	if err != nil {
		return results, err
	}
	for _, change := range unexplainedPipChanges("upgrade", named, before, after) {
		changes := []sdk.Change{change}
		results = append(results, sdk.Result{Item: change.Name, Status: diffItemStatus("upgrade", changes), Changes: changes})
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

// installedPackage is the copy of a package that Python uses. When pip removes
// it, another copy can take its place, such as the distribution's, so the
// location counts too.
type installedPackage struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Location string `json:"location"`
}

// listInstalledPackages queries pip list in the same interpreter and privilege
// scope as the mutating command, keyed by PEP 503 name. Only -v adds locations.
func listInstalledPackages(ctx context.Context, useSudo bool) (map[string]installedPackage, error) {
	output, err := pipOutput(ctx, useSudo, "list", "-v", "--format=json")
	if err != nil {
		return nil, err
	}
	var entries []installedPackage
	if err := json.Unmarshal([]byte(output), &entries); err != nil {
		return nil, fmt.Errorf("failed to parse pip list output: %w", err)
	}
	installed := make(map[string]installedPackage, len(entries))
	for _, entry := range entries {
		if key := normalizePackageName(entry.Name); key != "" {
			installed[key] = entry
		}
	}
	return installed, nil
}

// runPipWithSnapshot lists installed packages before and after execPip.
// If the before-list fails, pip is not run. If the after-list fails, the error
// states that pip ran but its result could not be checked.
func runPipWithSnapshot(ctx context.Context, cc *sdk.CommandContext, useSudo bool, args ...string) (before, after map[string]installedPackage, err error) {
	before, err = listInstalledPackages(ctx, useSudo)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list installed packages before pip %s: %w", args[0], err)
	}
	if err := execPip(ctx, cc, useSudo, args...); err != nil {
		return nil, nil, err
	}
	after, err = listInstalledPackages(ctx, useSudo)
	if err != nil {
		return nil, nil, fmt.Errorf("pip %s ran, but installed packages could not be checked: %w", args[0], err)
	}
	return before, after, nil
}

// diffPipResults builds per-item results from before/after pip list snapshots.
// Named items use their own normalized package names. Requirements-file items
// report the packages that the file names, and the changes that neither a file
// nor a named item explains. A file from the settings gets its own result.
func diffPipResults(op string, items []PipItem, files []string, before, after map[string]installedPackage) []sdk.Result {
	items = slices.Clone(items)
	for _, file := range files {
		if !slices.ContainsFunc(items, func(item PipItem) bool {
			return item.requirementsFile() != "" && filepath.Clean(item.requirementsFile()) == filepath.Clean(file)
		}) {
			items = append(items, PipItem{Requirements: file})
		}
	}

	explained := make(map[string]bool)
	for _, item := range items {
		for _, pkg := range item.effectivePackages() {
			explained[normalizePackageName(pkg)] = true
		}
	}
	// handleUpgrade updates pip itself in a separate step.
	separate := map[string]bool{"pip": op == "upgrade" && !explained["pip"]}

	fileChanges := changesByFile(unexplainedPipChanges(op, separate, before, after), explained, files)
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		var changes []sdk.Change
		for _, pkg := range item.effectivePackages() {
			if change, ok := packageDiffChange(op, pkg, before, after); ok {
				changes = append(changes, change)
			}
		}
		if file := item.requirementsFile(); file != "" {
			changes = append(changes, fileChanges[filepath.Clean(file)]...)
		}
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  diffItemStatus(op, changes),
			Changes: changes,
		})
	}
	return results
}

var (
	// requirementName matches the package name that starts a requirements line.
	requirementName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*`)
	// requirementInclude matches a line that reads another requirements file.
	requirementInclude = regexp.MustCompile(`^(?:-r|--requirement)[ \t=]*(\S+)`)
)

// readRequirements collects the names in a requirements file and the files it
// includes. It reports whether the file asks pip for anything at all.
func readRequirements(file string, names map[string]bool, seen map[string]bool) bool {
	file = filepath.Clean(file)
	if seen[file] {
		return false
	}
	seen[file] = true
	text, err := fs.ReadFile(os.DirFS(filepath.Dir(file)), filepath.Base(file))
	if err != nil {
		// pip could read it, so it can be the source of any change.
		return true
	}
	asks := false
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSpace(line)
		if include := requirementInclude.FindStringSubmatch(line); include != nil {
			if !filepath.IsAbs(include[1]) {
				include[1] = filepath.Join(filepath.Dir(file), include[1])
			}
			asks = readRequirements(include[1], names, seen) || asks
			continue
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			asks = true
			names[normalizePackageName(requirementName.FindString(line))] = true
		}
	}
	return asks
}

// changesByFile gives each requirements file the changes of the packages it
// names. pip does not say which file brought in any other package, such as a
// dependency, so every file that asks for something gets those, unless an item
// named the package.
func changesByFile(changes []sdk.Change, explained map[string]bool, files []string) map[string][]sdk.Change {
	named := make(map[string][]string, len(files))
	var asking []string
	for _, file := range files {
		names := make(map[string]bool)
		if readRequirements(file, names, make(map[string]bool)) {
			asking = append(asking, file)
		}
		for name := range names {
			named[name] = append(named[name], file)
		}
	}
	if len(asking) == 0 {
		asking = files
	}
	result := make(map[string][]sdk.Change, len(files))
	for _, change := range changes {
		name := normalizePackageName(change.Name)
		owners := named[name]
		if len(owners) == 0 && !explained[name] {
			owners = asking
		}
		for _, file := range owners {
			file = filepath.Clean(file)
			result[file] = append(result[file], change)
		}
	}
	return result
}

func packageDiffChange(op, pkg string, before, after map[string]installedPackage) (sdk.Change, bool) {
	norm := normalizePackageName(pkg)
	beforePkg, had := before[norm]
	afterPkg, has := after[norm]
	switch op {
	case "uninstall":
		if had && beforePkg != afterPkg {
			return sdk.Change{Kind: "package", Action: "removed", Name: pkg}, true
		}
	case "install":
		if has && beforePkg != afterPkg {
			return sdk.Change{Kind: "package", Action: "installed", Name: pkg, Version: afterPkg.Version}, true
		}
	case "upgrade":
		if !had && has {
			return sdk.Change{Kind: "package", Action: "installed", Name: pkg, Version: afterPkg.Version}, true
		}
		if had && has && beforePkg.Version != afterPkg.Version {
			return sdk.Change{Kind: "package", Action: "upgraded", Name: pkg, Version: afterPkg.Version}, true
		}
	}
	return sdk.Change{}, false
}

func unexplainedPipChanges(op string, explained map[string]bool, before, after map[string]installedPackage) []sdk.Change {
	var changes []sdk.Change
	if op == "uninstall" {
		for norm, pkg := range before {
			if explained[norm] {
				continue
			}
			if after[norm] != pkg {
				changes = append(changes, sdk.Change{Kind: "package", Action: "removed", Name: pkg.Name})
			}
		}
	} else {
		for norm, afterPkg := range after {
			if explained[norm] {
				continue
			}
			beforePkg, had := before[norm]
			if !had {
				changes = append(changes, sdk.Change{Kind: "package", Action: "installed", Name: afterPkg.Name, Version: afterPkg.Version})
			} else if beforePkg.Version != afterPkg.Version || (op == "install" && beforePkg != afterPkg) {
				action := "installed"
				if op == "upgrade" {
					action = "upgraded"
				}
				changes = append(changes, sdk.Change{Kind: "package", Action: action, Name: afterPkg.Name, Version: afterPkg.Version})
			}
		}
	}
	slices.SortFunc(changes, func(a, b sdk.Change) int {
		return cmp.Compare(normalizePackageName(a.Name), normalizePackageName(b.Name))
	})
	return changes
}

func diffItemStatus(op string, changes []sdk.Change) sdk.ResultStatus {
	if len(changes) == 0 {
		if op == "uninstall" {
			return sdk.StatusNotInstalled
		}
		return sdk.StatusAlreadyInstalled
	}
	switch op {
	case "uninstall":
		return sdk.StatusRemoved
	case "upgrade":
		for _, c := range changes {
			if c.Action == "upgraded" {
				return sdk.StatusUpgraded
			}
		}
		return sdk.StatusInstalled
	default:
		return sdk.StatusInstalled
	}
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
