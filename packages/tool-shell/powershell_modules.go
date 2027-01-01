package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

const (
	psModulesCommand      = "powershell-modules"
	psModuleChangeKind    = "powershell-module"
	psActionApply         = "apply"
	psActionRemove        = "remove"
	defaultPSRepository   = "PSGallery"
	psScopeCurrentUser    = "CurrentUser"
	psModulesUsageMessage = "usage: powershell-modules <apply|remove> [module...]"
)

type psModuleSpec struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type psModulesRequest struct {
	action     string
	targets    []string
	modules    []psModuleSpec
	repository string
}

// psDependency is a module that Install-Module would bring along. It fetches the
// exact version the gallery resolves, even when another one is installed.
type psDependency struct{ name, version string }

// errPSModuleAbsent means PowerShell answered and doesn't have the module.
var errPSModuleAbsent = errors.New("not found in the CurrentUser location after install")

type psInstallPlan struct {
	spec           psModuleSpec
	found          psFoundModule
	depends        []psDependency
	deps           []string // keys of listed modules to install first
	replaceOld     []psModuleRecord
	sourceLocation string
}

type psEditionPlan struct {
	dryRun       bool
	edition      powershell.Edition
	policyErr    string
	repoErr      string
	repoLocation string
	userRoot     string
	local        []psLocalModule
	satisfied    []psModuleSpec
	skipped      map[string]string // lower(name) -> min PowerShell version
	moduleErrs   map[string]string // lower(name) -> error message
	installs     map[string]psInstallPlan
	installOrder []string
	removals     []psModuleRecord
}

type psModuleResultData struct {
	Edition    string `json:"edition"`
	Module     string `json:"module,omitempty"`
	Version    string `json:"version,omitempty"`
	Scope      string `json:"scope"`
	Repository string `json:"repository,omitempty"`
	GalleryURL string `json:"gallery_url,omitempty"`
	Error      string `json:"error,omitempty"`
	DryRun     bool   `json:"dry_run,omitempty"`
}

func resolvePSModulesRequest(items []ShellItem, settings ShellSettings) (psModulesRequest, error) {
	action, targets, err := resolvePSModulesAction(items, settings)
	if err != nil {
		return psModulesRequest{}, err
	}
	repo := strings.TrimSpace(settings.PowerShellRepository)
	if repo == "" {
		repo = defaultPSRepository
	}
	if err := validatePSRepoName(repo); err != nil {
		return psModulesRequest{}, err
	}
	modules, err := parsePSModuleSpecs(settings.PowerShellModules)
	if err != nil {
		return psModulesRequest{}, err
	}
	return psModulesRequest{
		action:     action,
		targets:    targets,
		modules:    modules,
		repository: repo,
	}, nil
}

// collectPSModuleArgs returns no action for a blank argument: dropping it would
// turn the removal of one module into the removal of all.
func collectPSModuleArgs(items []ShellItem, initialAction string) (string, []string) {
	action := initialAction
	var rawArgs []string
	for _, item := range items {
		if action == "" && strings.TrimSpace(item.Action) != "" {
			action = strings.TrimSpace(item.Action)
		}
		tokens := itemTokens(item)
		if slices.Contains(tokens, "") {
			return "", nil
		}
		rawArgs = append(rawArgs, tokens...)
	}
	if action == "" && len(rawArgs) > 0 {
		action = rawArgs[0]
		rawArgs = rawArgs[1:]
	}
	return action, rawArgs
}

func itemTokens(item ShellItem) []string {
	if len(item.Packages) > 0 {
		tokens := make([]string, 0, len(item.Packages))
		for _, pkg := range item.Packages {
			tokens = append(tokens, strings.TrimSpace(pkg))
		}
		return tokens
	}
	if id := strings.TrimSpace(item.ID); id != "" {
		return []string{id}
	}
	return nil
}

func resolvePSModulesAction(items []ShellItem, settings ShellSettings) (string, []string, error) {
	action, rawArgs := collectPSModuleArgs(items, strings.TrimSpace(settings.Action))
	if action != psActionApply && action != psActionRemove {
		return "", nil, errors.New(psModulesUsageMessage)
	}
	if action == psActionApply && len(rawArgs) > 0 {
		return "", nil, errors.New(psModulesUsageMessage)
	}
	targets := make([]string, 0, len(rawArgs))
	for _, name := range rawArgs {
		if err := validatePSModuleName(name); err != nil {
			return "", nil, err
		}
		targets = append(targets, name)
	}
	return action, targets, nil
}

func parsePSModuleSpecs(raw json.RawMessage) ([]psModuleSpec, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, fmt.Errorf("decode powershell_modules: %w", err)
	}
	specs := make([]psModuleSpec, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for i, entry := range entries {
		spec, err := parseOnePSModuleSpec(entry)
		if err != nil {
			return nil, fmt.Errorf("powershell_modules[%d]: %w", i, err)
		}
		key := strings.ToLower(spec.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate PowerShell module %q in powershell_modules", spec.Name)
		}
		seen[key] = true
		specs = append(specs, spec)
	}
	return specs, nil
}

func parseOnePSModuleSpec(raw json.RawMessage) (psModuleSpec, error) {
	var asName string
	if err := json.Unmarshal(raw, &asName); err == nil {
		asName = strings.TrimSpace(asName)
		if err := validatePSModuleName(asName); err != nil {
			return psModuleSpec{}, err
		}
		return psModuleSpec{Name: asName}, nil
	}
	var spec psModuleSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return psModuleSpec{}, fmt.Errorf("expected module name string or {name, version} object: %w", err)
	}
	spec.Name = strings.TrimSpace(spec.Name)
	spec.Version = strings.TrimSpace(spec.Version)
	if err := validatePSModuleName(spec.Name); err != nil {
		return psModuleSpec{}, err
	}
	if spec.Version != "" {
		if err := validatePSVersion(spec.Version); err != nil {
			return psModuleSpec{}, err
		}
	}
	return spec, nil
}

func isBlockingModulePolicy(policy string) bool {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "", "restricted", "allsigned", "unreadable":
		return true
	default:
		return false
	}
}

func modulePolicyError(ed powershell.Edition) string {
	policy := strings.TrimSpace(ed.Policy)
	if policy == "" {
		policy = "unreadable"
	}
	if ed.Blocked != "" {
		return fmt.Sprintf("%s: %s", ed.Name, ed.Blocked)
	}
	return fmt.Sprintf("%s: PowerShell execution policy %s blocks module operations. Review Get-ExecutionPolicy -List before running Set-ExecutionPolicy -Scope CurrentUser RemoteSigned. DevEx does not change execution policy.", ed.Name, policy)
}

func untrustedRepoError(ed powershell.Edition, repo string, exists bool, policy string) string {
	if !exists {
		return fmt.Sprintf("%s: repository %s is not registered or trusted. Register it and run: Set-PSRepository -Name %s -InstallationPolicy Trusted. DevEx does not change repository trust.", ed.Name, repo, repo)
	}
	if policy == "" {
		policy = "Untrusted"
	}
	return fmt.Sprintf("%s: repository %s is not trusted (policy: %s). Run: Set-PSRepository -Name %s -InstallationPolicy Trusted. DevEx does not change repository trust.", ed.Name, repo, policy, repo)
}

func missingNuGetError(ed powershell.Edition) string {
	return fmt.Sprintf("%s: NuGet package provider (>= 2.8.5.201) is not installed. Run: Install-PackageProvider -Name NuGet -MinimumVersion 2.8.5.201 -Scope CurrentUser. DevEx does not install package providers automatically.", ed.Name)
}

func psVersionAtLeast(have, want string) (bool, error) {
	want = strings.TrimSpace(want)
	if want == "" {
		return true, nil
	}
	haveParts, err := parsePSVersionParts(have)
	if err != nil {
		return false, err
	}
	wantParts, err := parsePSVersionParts(want)
	if err != nil {
		return false, err
	}
	maxLen := max(len(haveParts), len(wantParts))
	for i := range maxLen {
		var h, w int
		if i < len(haveParts) {
			h = haveParts[i]
		}
		if i < len(wantParts) {
			w = wantParts[i]
		}
		if h != w {
			return h > w, nil
		}
	}
	return true, nil
}

func parsePSVersionParts(raw string) ([]int, error) {
	core, _, _ := strings.Cut(strings.TrimSpace(raw), "-")
	if core == "" {
		return nil, fmt.Errorf("empty PowerShell version")
	}
	segments := strings.Split(core, ".")
	parts := make([]int, 0, len(segments))
	for _, seg := range segments {
		n, err := strconv.Atoi(seg)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid PowerShell version %q", raw)
		}
		parts = append(parts, n)
	}
	return parts, nil
}

func (p *ShellPlugin) handlePowerShellModules(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	req, err := resolvePSModulesRequest(items, settings)
	if err != nil {
		return nil, err
	}
	editions, err := discoverPowerShellEditions(ctx, "module management")
	if err != nil {
		return nil, err
	}
	if !cc.Options.DryRun {
		unlock, err := lockPSModuleState()
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	state, err := loadPSModuleState()
	if err != nil {
		return nil, err
	}
	changes := sdk.NewChanges(cc.Options.DryRun)
	run := p.runPSModulesApply
	if req.action == psActionRemove {
		run = p.runPSModulesRemove
	}
	results, err := run(ctx, req, editions, state, changes, cc.Options.DryRun)
	if cc.Options.DryRun {
		printPSPlan(changes.Description(p.Info().Name, psModulesCommand, nil))
	} else {
		printPSModuleResults(results)
	}
	return results, err
}

// printPSPlan shows a dry run to someone who runs the command by hand.
func printPSPlan(plan sdk.Description) {
	for _, action := range plan.Actions {
		if action.Kind == sdk.ActionFile {
			fmt.Printf("%s: %s\n", action.Target, action.Detail)
		} else {
			fmt.Printf("Would %s\n", action.Detail)
		}
	}
	for _, note := range plan.Notes {
		fmt.Println(note)
	}
}

func printPSModuleResults(results []sdk.Result) {
	for _, res := range results {
		if res.Error == "" {
			fmt.Println(strings.TrimSpace(fmt.Sprintf("%s %s: %s", res.Item, res.Version, res.Status)))
		}
	}
}

func (p *ShellPlugin) describePowerShellModules(ctx context.Context, items []ShellItem, settings ShellSettings) (sdk.Description, error) {
	req, err := resolvePSModulesRequest(items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	editions, err := discoverPowerShellEditions(ctx, "module management")
	if err != nil {
		return sdk.Description{}, err
	}
	state, err := loadPSModuleState()
	if err != nil {
		return sdk.Description{}, err
	}
	changes := sdk.NewChanges(true)
	if req.action == psActionRemove {
		_, _ = p.runPSModulesRemove(ctx, req, editions, state, changes, true)
		return changes.Description(p.Info().Name, psModulesCommand, append([]string{psActionRemove}, req.targets...)), nil
	}
	_, _ = p.runPSModulesApply(ctx, req, editions, state, changes, true)
	return changes.Description(p.Info().Name, psModulesCommand, []string{psActionApply}), nil
}

func listLocalModules(ctx context.Context, ed powershell.Edition, names []string) (string, []psLocalModule, error) {
	if len(names) == 0 {
		return "", nil, nil
	}
	script, err := buildListModulesScript(names)
	if err != nil {
		return "", nil, err
	}
	out, err := psRunScript(ctx, ed, script)
	if err != nil {
		return "", nil, fmt.Errorf("%s: list installed modules: %w", ed.Name, err)
	}
	resp, err := decodePSJSON[psListModulesResp](out)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", ed.Name, err)
	}
	return resp.UserRoot, resp.Modules, nil
}

func collectInspectionNames(specs []psModuleSpec, owned []psModuleRecord) []string {
	seen := make(map[string]bool)
	var names []string
	add := func(name string) {
		key := strings.ToLower(name)
		if !seen[key] {
			seen[key] = true
			names = append(names, name)
		}
	}
	for _, spec := range specs {
		add(spec.Name)
	}
	for _, rec := range owned {
		add(rec.Name)
	}
	return names
}

func (p *ShellPlugin) runPSModulesApply(ctx context.Context, req psModulesRequest, editions []powershell.Edition, state *psModuleState, changes *sdk.Changes, dryRun bool) ([]sdk.Result, error) {
	plans := make([]*psEditionPlan, 0, len(editions))
	for _, ed := range editions {
		plans = append(plans, planApplyForEdition(ctx, req, ed, state, changes, dryRun))
	}
	promoteIncompatibleModules(req.modules, plans)

	var results []sdk.Result
	var errs []error
	for _, plan := range plans {
		edResults, edErrs := executeEditionApplyPlan(ctx, req, plan, state, changes, dryRun)
		results = append(results, edResults...)
		errs = append(errs, edErrs...)
	}
	if len(results) == 0 && len(errs) == 0 {
		data, _ := json.Marshal(map[string]any{"action": psActionApply, "dry_run": dryRun})
		results = append(results, sdk.Result{Item: psModulesCommand, Status: sdk.StatusAlreadyInstalled, Data: data})
	}
	if len(errs) > 0 {
		return results, errors.Join(errs...)
	}
	return results, nil
}

// settlePSPending tells the user about modules that an interrupted run may have
// installed, because DevEx leaves them alone from then on.
func settlePSPending(ed powershell.Edition, userRoot string, local []psLocalModule, state *psModuleState, changes *sdk.Changes, dryRun bool) error {
	changed, unclaimed := state.settlePending(psEditionKey(ed), userRoot, local)
	for _, rec := range unclaimed {
		msg := fmt.Sprintf("%s: %s %s is there after an interrupted install. DevEx can't tell who installed it and won't remove it", ed.Name, rec.Name, rec.Version)
		changes.Note(msg)
		if !dryRun {
			fmt.Println(msg)
		}
	}
	if !changed || dryRun {
		return nil
	}
	return savePSModuleState(state)
}

func planApplyForEdition(ctx context.Context, req psModulesRequest, ed powershell.Edition, state *psModuleState, changes *sdk.Changes, dryRun bool) *psEditionPlan {
	plan := &psEditionPlan{
		dryRun:     dryRun,
		edition:    ed,
		skipped:    make(map[string]string),
		moduleErrs: make(map[string]string),
		installs:   make(map[string]psInstallPlan),
	}
	if isBlockingModulePolicy(ed.Policy) {
		plan.policyErr = modulePolicyError(ed)
		return plan
	}
	edKey := psEditionKey(ed)
	names := collectInspectionNames(req.modules, state.ownedForEdition(edKey))
	userRoot, local, err := listLocalModules(ctx, ed, names)
	if err != nil {
		plan.policyErr = err.Error()
		return plan
	}
	plan.userRoot = userRoot
	plan.local = local
	if err := settlePSPending(ed, userRoot, local, state, changes, dryRun); err != nil {
		plan.policyErr = err.Error()
		return plan
	}

	configured := make(map[string]psModuleSpec, len(req.modules))
	for _, spec := range req.modules {
		configured[strings.ToLower(spec.Name)] = spec
	}
	plan.removals = findDroppedOwned(state.ownedForEdition(edKey), configured, local)
	needed := classifyConfiguredModules(req.modules, local, plan)
	if len(needed) == 0 || !checkEditionRepoForInstall(ctx, ed, req.repository, plan) {
		return plan
	}
	resolveNeededModules(ctx, req, plan, state, configured, needed)
	return plan
}

// findDroppedOwned lists DevEx's modules that the configuration no longer asks
// for, newest first, because a dependency was installed before its dependents.
func findDroppedOwned(owned []psModuleRecord, configured map[string]psModuleSpec, local []psLocalModule) []psModuleRecord {
	var dropped []psModuleRecord
	for _, rec := range slices.Backward(owned) {
		spec, listed := configured[strings.ToLower(rec.Name)]
		_, pinned := hasInstalledModule(local, spec.Name, spec.Version)
		if !listed || (spec.Version != "" && pinned && !samePSVersion(rec.Version, spec.Version)) {
			dropped = append(dropped, rec)
		}
	}
	return dropped
}

func classifyConfiguredModules(specs []psModuleSpec, local []psLocalModule, plan *psEditionPlan) []psModuleSpec {
	var needed []psModuleSpec
	for _, spec := range specs {
		if _, ok := hasInstalledModule(local, spec.Name, spec.Version); ok {
			plan.satisfied = append(plan.satisfied, spec)
			continue
		}
		needed = append(needed, spec)
	}
	return needed
}

// query runs a script that loads PowerShellGet.
func (plan *psEditionPlan) query(ctx context.Context, script string) ([]byte, error) {
	if plan.dryRun {
		script = withoutNewFolders(script)
	}
	return psRunScript(ctx, plan.edition, script)
}

// staying lists the installed modules that this run doesn't remove.
func (plan *psEditionPlan) staying() []psLocalModule {
	leaving := slices.Clone(plan.removals)
	for _, inst := range plan.installs {
		leaving = append(leaving, inst.replaceOld...)
	}
	return slices.DeleteFunc(slices.Clone(plan.local), func(mod psLocalModule) bool {
		return slices.ContainsFunc(leaving, func(rec psModuleRecord) bool {
			return hasCurrentUserModule([]psLocalModule{mod}, plan.userRoot, rec.Name, rec.Version)
		})
	})
}

func checkEditionRepoForInstall(ctx context.Context, ed powershell.Edition, repo string, plan *psEditionPlan) bool {
	script, err := buildCheckRepoScript(repo)
	if err != nil {
		plan.repoErr = err.Error()
		return false
	}
	out, err := plan.query(ctx, script)
	if err != nil {
		plan.repoErr = fmt.Sprintf("%s: check repository %s: %v", ed.Name, repo, err)
		return false
	}
	resp, err := decodePSJSON[psRepoCheckResp](out)
	if err != nil {
		plan.repoErr = fmt.Sprintf("%s: %v", ed.Name, err)
		return false
	}
	if !resp.RepoExists || !strings.EqualFold(resp.InstallationPolicy, "Trusted") {
		plan.repoErr = untrustedRepoError(ed, repo, resp.RepoExists, resp.InstallationPolicy)
		return false
	}
	if !resp.NuGetOK {
		plan.repoErr = missingNuGetError(ed)
		return false
	}
	plan.repoLocation = resp.SourceLocation
	return true
}

func resolveNeededModules(ctx context.Context, req psModulesRequest, plan *psEditionPlan, state *psModuleState, configured map[string]psModuleSpec, needed []psModuleSpec) {
	for _, spec := range needed {
		resolveOneNeededModule(ctx, req.repository, plan, state, spec)
	}
	depsByModule := make(map[string][]string)
	refused := make(map[string]string)
	for key, inst := range plan.installs {
		deps, err := checkModuleDependencies(ctx, plan, inst, configured)
		if err != nil {
			refused[key] = err.Error()
			continue
		}
		inst.deps, depsByModule[key] = deps, deps
		plan.installs[key] = inst
	}
	for key, reason := range refused {
		plan.moduleErrs[key] = reason
		delete(plan.installs, key)
	}
	plan.installOrder = orderModuleInstalls(needed, plan.installs, depsByModule)
}

func resolveOneNeededModule(ctx context.Context, repo string, plan *psEditionPlan, state *psModuleState, spec psModuleSpec) {
	ed := plan.edition
	key := strings.ToLower(spec.Name)
	found, err := queryFindModule(ctx, plan, spec, repo)
	if err != nil {
		plan.moduleErrs[key] = err.Error()
		return
	}
	target, depends, err := extractFoundTarget(spec, found)
	if err != nil {
		plan.moduleErrs[key] = err.Error()
		return
	}
	ok, err := psVersionAtLeast(ed.Version, target.PowerShellVersion)
	if err != nil {
		plan.moduleErrs[key] = fmt.Sprintf("%s: invalid PowerShellVersion %q for %s", ed.Name, target.PowerShellVersion, spec.Name)
		return
	}
	if !ok {
		plan.skipped[key] = target.PowerShellVersion
		return
	}
	loc := target.SourceLocation
	if loc == "" {
		loc = plan.repoLocation
	}
	plan.installs[key] = psInstallPlan{
		spec:           spec,
		found:          target,
		depends:        depends,
		replaceOld:     ownedOtherVersions(state.ownedByName(psEditionKey(ed), spec.Name), target.Version),
		sourceLocation: loc,
	}
}

func ownedOtherVersions(records []psModuleRecord, newVersion string) []psModuleRecord {
	var old []psModuleRecord
	for _, rec := range records {
		if !samePSVersion(rec.Version, newVersion) {
			old = append(old, rec)
		}
	}
	return old
}

func queryFindModule(ctx context.Context, plan *psEditionPlan, spec psModuleSpec, repo string) ([]psFoundModule, error) {
	ed := plan.edition
	script, err := buildFindModuleScript(spec.Name, spec.Version, repo)
	if err != nil {
		return nil, err
	}
	out, err := plan.query(ctx, script)
	if err != nil {
		return nil, fmt.Errorf("%s: find module %s: %w", ed.Name, formatSpecLabel(spec), err)
	}
	resp, err := decodePSJSON[psFindModuleResp](out)
	if err != nil {
		return nil, fmt.Errorf("%s: find module %s: %w", ed.Name, formatSpecLabel(spec), err)
	}
	return resp.Modules, nil
}

func extractFoundTarget(spec psModuleSpec, found []psFoundModule) (psFoundModule, []psDependency, error) {
	i := slices.IndexFunc(found, func(m psFoundModule) bool { return strings.EqualFold(m.Name, spec.Name) })
	if i < 0 {
		return psFoundModule{}, nil, fmt.Errorf("module %s was not found in repository", formatSpecLabel(spec))
	}
	target := found[i]
	if err := validatePSModuleName(target.Name); err != nil {
		return psFoundModule{}, nil, err
	}
	if err := validatePSVersion(target.Version); err != nil {
		return psFoundModule{}, nil, err
	}
	var depends []psDependency
	seen := map[string]bool{strings.ToLower(target.Name): true}
	add := func(name, version string) {
		if key := strings.ToLower(strings.TrimSpace(name)); key != "" && !seen[key] {
			seen[key] = true
			depends = append(depends, psDependency{name: strings.TrimSpace(name), version: version})
		}
	}
	for _, mod := range found {
		add(mod.Name, mod.Version)
	}
	// A dependency that the search named but didn't return has no known version.
	for _, mod := range found {
		for _, name := range mod.Dependencies {
			add(name, "")
		}
	}
	return target, depends, nil
}

// checkModuleDependencies returns the listed modules to install before inst. It
// refuses any dependency that Install-Module would fetch on its own.
func checkModuleDependencies(ctx context.Context, plan *psEditionPlan, inst psInstallPlan, configured map[string]psModuleSpec) ([]string, error) {
	if err := loadDependencyLocals(ctx, plan, inst); err != nil {
		return nil, err
	}
	var first []string
	staying := plan.staying()
	for _, dep := range inst.depends {
		if _, ok := hasInstalledModule(staying, dep.name, dep.version); ok {
			continue
		}
		key := strings.ToLower(dep.name)
		_, listed := configured[key]
		planned, installing := plan.installs[key]
		have, installed := hasInstalledModule(staying, dep.name, "")
		if installing {
			have, installed = planned.found.Version, true
		}
		switch {
		case installing && (dep.version == "" || samePSVersion(have, dep.version)), listed && !installed:
			first = append(first, key)
		case installed:
			return nil, fmt.Errorf("%s: refusing to install %s because it needs %s %s, not %s. Add %s with version %s to plugins.tool-shell.powershell_modules",
				plan.edition.Name, inst.found.Name, dep.name, dep.version, have, dep.name, dep.version)
		default:
			return nil, fmt.Errorf("%s: refusing to install %s because dependency %s is neither installed nor listed in plugins.tool-shell.powershell_modules", plan.edition.Name, inst.found.Name, dep.name)
		}
	}
	return first, nil
}

func loadDependencyLocals(ctx context.Context, plan *psEditionPlan, inst psInstallPlan) error {
	var names []string
	for _, dep := range inst.depends {
		if err := validatePSModuleName(dep.name); err != nil {
			return fmt.Errorf("%s: module %s has an invalid dependency: %w", plan.edition.Name, inst.found.Name, err)
		}
		if _, ok := hasInstalledModule(plan.local, dep.name, ""); !ok {
			names = append(names, dep.name)
		}
	}
	_, extra, err := listLocalModules(ctx, plan.edition, names)
	plan.local = append(plan.local, extra...)
	return err
}

func orderModuleInstalls(needed []psModuleSpec, installs map[string]psInstallPlan, deps map[string][]string) []string {
	var order []string
	visited := make(map[string]int) // 0=unvisited, 1=visiting, 2=done
	var visit func(key string)
	visit = func(key string) {
		if visited[key] != 0 {
			return
		}
		if _, ok := installs[key]; !ok {
			return
		}
		visited[key] = 1
		for _, dep := range deps[key] {
			visit(dep)
		}
		visited[key] = 2
		order = append(order, key)
	}
	for _, spec := range needed {
		visit(strings.ToLower(spec.Name))
	}
	return order
}

func promoteIncompatibleModules(specs []psModuleSpec, plans []*psEditionPlan) {
	for _, spec := range specs {
		key := strings.ToLower(spec.Name)
		if anyEditionTakesModule(plans, spec, key) {
			continue
		}
		for _, plan := range plans {
			if reqVer, skipped := plan.skipped[key]; skipped {
				delete(plan.skipped, key)
				plan.moduleErrs[key] = fmt.Sprintf("module %s requires PowerShell %s or newer; no installed PowerShell edition satisfies this requirement", spec.Name, reqVer)
			}
		}
	}
}

func anyEditionTakesModule(plans []*psEditionPlan, spec psModuleSpec, key string) bool {
	for _, plan := range plans {
		if plan.policyErr != "" || plan.repoErr != "" {
			continue
		}
		if _, skipped := plan.skipped[key]; skipped {
			continue
		}
		if _, ok := plan.installs[key]; ok {
			return true
		}
		if slices.ContainsFunc(plan.satisfied, func(s psModuleSpec) bool { return strings.EqualFold(s.Name, spec.Name) }) {
			return true
		}
	}
	return false
}

func executeEditionApplyPlan(ctx context.Context, req psModulesRequest, plan *psEditionPlan, state *psModuleState, changes *sdk.Changes, dryRun bool) ([]sdk.Result, []error) {
	ed := plan.edition
	if plan.policyErr != "" {
		recordRefusal(changes, ed.Name, plan.policyErr)
		return []sdk.Result{psFailedResult(ed.Name, ed, "", plan.policyErr, dryRun)}, []error{errors.New(plan.policyErr)}
	}
	var results []sdk.Result
	var errs []error
	if plan.repoErr != "" {
		recordRefusal(changes, ed.Name, plan.repoErr)
		results = append(results, psFailedResult(ed.Name, ed, "", plan.repoErr, dryRun))
		errs = append(errs, errors.New(plan.repoErr))
	}

	installedOK := make(map[string]bool)
	for _, spec := range plan.satisfied {
		ver, _ := hasInstalledModule(plan.local, spec.Name, spec.Version)
		changes.Note(fmt.Sprintf("%s: %s %s is already installed", ed.Name, spec.Name, ver))
		results = append(results, psModuleResult(ed, spec.Name, ver, req.repository, "", sdk.StatusAlreadyInstalled, nil, dryRun))
		installedOK[strings.ToLower(spec.Name)] = true
	}
	skipResults, skipErrs := reportSkippedAndFailed(req, plan, changes, dryRun)
	results = append(results, skipResults...)
	errs = append(errs, skipErrs...)

	for _, key := range plan.installOrder {
		res, err := executeOneInstall(ctx, req, plan, plan.installs[key], state, changes, installedOK, dryRun)
		results = append(results, res)
		if err != nil {
			errs = append(errs, err)
		} else {
			installedOK[key] = true
		}
	}
	for _, rec := range plan.removals {
		res, err := executeOneRemoval(ctx, ed, plan.userRoot, plan.local, rec, state, changes, dryRun)
		results = append(results, res)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return results, errs
}

func reportSkippedAndFailed(req psModulesRequest, plan *psEditionPlan, changes *sdk.Changes, dryRun bool) ([]sdk.Result, []error) {
	ed := plan.edition
	var results []sdk.Result
	var errs []error
	for _, spec := range req.modules {
		key := strings.ToLower(spec.Name)
		if minVer, ok := plan.skipped[key]; ok {
			msg := fmt.Sprintf("skipping %s for %s (%s): requires PowerShell %s or newer", spec.Name, ed.Name, ed.Version, minVer)
			fmt.Println(msg)
			changes.Note(msg)
			results = append(results, psModuleResult(ed, spec.Name, spec.Version, req.repository, "", sdk.StatusSkipped, nil, dryRun))
		}
		if errMsg, ok := plan.moduleErrs[key]; ok {
			recordRefusal(changes, psResultItem(ed, spec.Name), errMsg)
			results = append(results, psFailedResult(psResultItem(ed, spec.Name), ed, spec.Name, errMsg, dryRun))
			errs = append(errs, errors.New(errMsg))
		}
	}
	return results, errs
}

func executeOneInstall(ctx context.Context, req psModulesRequest, plan *psEditionPlan, inst psInstallPlan, state *psModuleState, changes *sdk.Changes, installedOK map[string]bool, dryRun bool) (sdk.Result, error) {
	ed := plan.edition
	mod := inst.found
	if missingDep := firstMissingDependency(inst.deps, installedOK); missingDep != "" {
		msg := fmt.Sprintf("%s: cannot install %s because listed dependency %s was not installed", ed.Name, mod.Name, missingDep)
		recordRefusal(changes, psResultItem(ed, mod.Name), msg)
		return psFailedResult(psResultItem(ed, mod.Name), ed, mod.Name, msg, dryRun), errors.New(msg)
	}
	if err := checkReplaceable(plan, inst.replaceOld); err != nil {
		msg := fmt.Sprintf("%s: cannot install %s %s: %v", ed.Name, mod.Name, mod.Version, err)
		recordRefusal(changes, psResultItem(ed, mod.Name), msg)
		return psFailedResult(psResultItem(ed, mod.Name), ed, mod.Name, msg, dryRun), errors.New(msg)
	}
	recordPlannedInstall(changes, plan, mod, req.repository, inst)
	if dryRun {
		return psModuleResult(ed, mod.Name, mod.Version, req.repository, inst.sourceLocation, sdk.StatusPlanned, nil, true), nil
	}

	edKey := psEditionKey(ed)
	state.set(psModuleRecord{Edition: edKey, Name: mod.Name, Version: mod.Version, Status: psStatePending})
	if err := savePSModuleState(state); err != nil {
		return psFailedResult(psResultItem(ed, mod.Name), ed, mod.Name, err.Error(), false), err
	}
	if err := runInstallAndVerify(ctx, ed, mod.Name, mod.Version, req.repository, state); err != nil {
		return psFailedResult(psResultItem(ed, mod.Name), ed, mod.Name, err.Error(), false), err
	}

	state.set(psModuleRecord{Edition: edKey, Name: mod.Name, Version: mod.Version, Status: psStateInstalled})
	if err := savePSModuleState(state); err != nil {
		return psFailedResult(psResultItem(ed, mod.Name), ed, mod.Name, err.Error(), false), err
	}

	sdkChanges := []sdk.Change{{
		Kind:    psModuleChangeKind,
		Action:  "install",
		Name:    mod.Name,
		Version: mod.Version,
		Detail:  map[string]any{"edition": ed.Name, "scope": psScopeCurrentUser, "repository": req.repository},
	}}
	sdkChanges, err := removeReplacedVersions(ctx, ed, mod, inst.replaceOld, state, sdkChanges)
	if err != nil {
		return sdk.Result{Item: psResultItem(ed, mod.Name), Status: sdk.StatusFailed, Version: mod.Version, Changes: sdkChanges, Error: err.Error()}, err
	}
	return psModuleResult(ed, mod.Name, mod.Version, req.repository, inst.sourceLocation, sdk.StatusInstalled, sdkChanges, false), nil
}

func firstMissingDependency(deps []string, installedOK map[string]bool) string {
	for _, depKey := range deps {
		if !installedOK[depKey] {
			return depKey
		}
	}
	return ""
}

// checkReplaceable refuses an install whose old version, or whose own files
// later on, DevEx couldn't remove.
func checkReplaceable(plan *psEditionPlan, old []psModuleRecord) error {
	if err := checkLiteralPath(plan.userRoot); err != nil {
		return err
	}
	for _, rec := range old {
		if _, err := removableCopy(plan.local, plan.userRoot, rec); err != nil {
			return fmt.Errorf("it replaces %s: %w", rec.Version, err)
		}
	}
	return nil
}

func recordPlannedInstall(changes *sdk.Changes, plan *psEditionPlan, mod psFoundModule, repo string, inst psInstallPlan) {
	ed := plan.edition
	if isValidHTTPURL(inst.sourceLocation) {
		changes.Download(sdk.PlannedDownload{
			URL:    inst.sourceLocation,
			Detail: fmt.Sprintf("PowerShell module %s %s from %s (%s, scope %s)", mod.Name, mod.Version, repo, ed.Name, psScopeCurrentUser),
		})
	}
	detail := fmt.Sprintf("install PowerShell module %s %s for %s (scope %s, repository %s)", mod.Name, mod.Version, ed.Name, psScopeCurrentUser, repo)
	for _, old := range inst.replaceOld {
		if !hasCurrentUserModule(plan.local, plan.userRoot, old.Name, old.Version) {
			continue
		}
		detail += fmt.Sprintf("; replaces DevEx-managed %s", old.Version)
	}
	_ = changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionPackage,
		Target: fmt.Sprintf("%s@%s", mod.Name, mod.Version),
		Scope:  sdk.ScopeUser,
		Detail: detail,
	}, nil)
}

func runInstallAndVerify(ctx context.Context, ed powershell.Edition, name, version, repo string, state *psModuleState) error {
	installScript, err := buildInstallModuleScript(name, version, repo)
	if err == nil {
		_, err = psRunScript(ctx, ed, installScript)
	}
	if err != nil {
		if absent := verifyInstalledModule(ctx, ed, name, version); errors.Is(absent, errPSModuleAbsent) {
			err = errors.Join(err, dropPendingRecord(ed, name, version, state))
		}
		return fmt.Errorf("%s: install %s %s: %w", ed.Name, name, version, err)
	}
	if err := verifyInstalledModule(ctx, ed, name, version); err != nil {
		if errors.Is(err, errPSModuleAbsent) {
			err = errors.Join(err, dropPendingRecord(ed, name, version, state))
		}
		return fmt.Errorf("%s: verify %s %s: %w", ed.Name, name, version, err)
	}
	return nil
}

func removeReplacedVersions(ctx context.Context, ed powershell.Edition, mod psFoundModule, replaceOld []psModuleRecord, state *psModuleState, sdkChanges []sdk.Change) ([]sdk.Change, error) {
	for _, old := range replaceOld {
		removed, err := uninstallOneVersion(ctx, ed, old, state)
		if err != nil {
			return sdkChanges, fmt.Errorf("%s: installed %s %s but failed to remove previous version %s: %w", ed.Name, mod.Name, mod.Version, old.Version, err)
		}
		if !removed {
			continue
		}
		sdkChanges = append(sdkChanges, sdk.Change{
			Kind:    psModuleChangeKind,
			Action:  "uninstall",
			Name:    old.Name,
			Version: old.Version,
			Detail:  map[string]any{"edition": ed.Name, "scope": psScopeCurrentUser},
		})
	}
	return sdkChanges, nil
}

// dropPendingRecord forgets an install that left nothing behind. When PowerShell
// can't say, the pending record stays, and the next run settles it.
func dropPendingRecord(ed powershell.Edition, name, version string, state *psModuleState) error {
	if !state.remove(psEditionKey(ed), name, version) {
		return nil
	}
	return savePSModuleState(state)
}

func verifyInstalledModule(ctx context.Context, ed powershell.Edition, name, version string) error {
	script, err := buildVerifyModuleScript(name, version)
	if err != nil {
		return err
	}
	out, err := psRunScript(ctx, ed, script)
	if err != nil {
		return err
	}
	resp, err := decodePSJSON[psVerifyModuleResp](out)
	if err != nil {
		return err
	}
	inInstalled := hasCurrentUserModule(resp.Installed, resp.UserRoot, name, version)
	inAvailable := hasCurrentUserModule(resp.Available, resp.UserRoot, name, version)
	if !inInstalled && !inAvailable {
		return fmt.Errorf("module %s %s: %w (%s)", name, version, errPSModuleAbsent, resp.UserRoot)
	}
	return nil
}

// checkLiteralPath refuses a folder that PowerShellGet, which passes it to
// Remove-Item -Path, would read as a pattern.
func checkLiteralPath(path string) error {
	if strings.ContainsAny(path, "[]`") {
		return fmt.Errorf("PowerShellGet reads the brackets or backtick in %s as a pattern and could remove another folder. Manage this module by hand", path)
	}
	return nil
}

// checkNoFiles fails while folder holds files of a module that is gone. Only the
// user can say that nothing in there is theirs.
func checkNoFiles(folder string) error {
	left, err := os.ReadDir(folder)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("its files are still in %s. Close every PowerShell window that uses the module, then delete that folder", folder)
	}
	return nil
}

// removableCopy returns the folder of rec's CurrentUser copy, or "" when it is
// gone. It refuses a copy that Uninstall-Module could mistake for another one,
// and one that an earlier uninstall removed only in part.
func removableCopy(mods []psLocalModule, userRoot string, rec psModuleRecord) (string, error) {
	var mine, other string
	for _, mod := range mods {
		switch {
		case !strings.EqualFold(mod.Name, rec.Name) || !samePSVersion(mod.Version, rec.Version):
		case isUnderUserRoot(mod.Location, userRoot):
			mine = mod.Location
		default:
			other = mod.Location
		}
	}
	if mine == "" {
		version, _, _ := strings.Cut(rec.Version, "-") // the folder has no prerelease tag
		return "", checkNoFiles(strings.Join([]string{userRoot, rec.Name, version}, "\\"))
	}
	if other != "" {
		return "", fmt.Errorf("the same version is also in %s, and Uninstall-Module could remove that copy. Delete the one in %s by hand", other, mine)
	}
	return mine, checkLiteralPath(mine)
}

// uninstallOneVersion reports whether it removed the CurrentUser copy. That is
// the only one DevEx owns, but Uninstall-Module takes just a name and version,
// and it can return before the files are gone.
func uninstallOneVersion(ctx context.Context, ed powershell.Edition, rec psModuleRecord, state *psModuleState) (bool, error) {
	userRoot, mods, err := listLocalModules(ctx, ed, []string{rec.Name})
	if err != nil {
		return false, err
	}
	location, err := removableCopy(mods, userRoot, rec)
	if err != nil {
		return false, err
	}
	if location != "" {
		script, err := buildUninstallModuleScript(rec.Name, rec.Version)
		if err != nil {
			return false, err
		}
		if _, err := psRunScript(ctx, ed, script); err != nil {
			return false, err
		}
		if userRoot, mods, err = listLocalModules(ctx, ed, []string{rec.Name}); err != nil {
			return false, err
		}
		if err := checkNoFiles(location); err != nil {
			return false, err
		}
		if hasCurrentUserModule(mods, userRoot, rec.Name, rec.Version) {
			return false, fmt.Errorf("PowerShell still lists it in %s", location)
		}
	}
	state.remove(rec.Edition, rec.Name, rec.Version)
	return location != "", savePSModuleState(state)
}

func executeOneRemoval(ctx context.Context, ed powershell.Edition, userRoot string, local []psLocalModule, rec psModuleRecord, state *psModuleState, changes *sdk.Changes, dryRun bool) (sdk.Result, error) {
	detail := fmt.Sprintf("uninstall DevEx-managed PowerShell module %s %s from %s (scope %s)", rec.Name, rec.Version, ed.Name, psScopeCurrentUser)
	location, err := removableCopy(local, userRoot, rec)
	if err != nil {
		msg := fmt.Sprintf("%s: uninstall %s %s: %v", ed.Name, rec.Name, rec.Version, err)
		recordRefusal(changes, psResultItem(ed, rec.Name), msg)
		return psFailedResult(psResultItem(ed, rec.Name), ed, rec.Name, msg, dryRun), errors.New(msg)
	}
	if location == "" {
		msg := fmt.Sprintf("%s: %s %s is no longer in %s, so there is nothing to uninstall", ed.Name, rec.Name, rec.Version, userRoot)
		changes.Note(msg)
		if !dryRun {
			fmt.Println(msg)
			state.remove(rec.Edition, rec.Name, rec.Version)
			if err := savePSModuleState(state); err != nil {
				return psFailedResult(psResultItem(ed, rec.Name), ed, rec.Name, err.Error(), false), err
			}
		}
		return psModuleResult(ed, rec.Name, rec.Version, "", "", sdk.StatusNotInstalled, nil, dryRun), nil
	}
	_ = changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionPackage,
		Target: fmt.Sprintf("%s@%s", rec.Name, rec.Version),
		Scope:  sdk.ScopeUser,
		Detail: detail,
	}, nil)
	if dryRun {
		return psModuleResult(ed, rec.Name, rec.Version, "", "", sdk.StatusPlanned, nil, true), nil
	}
	if _, err := uninstallOneVersion(ctx, ed, rec, state); err != nil {
		msg := fmt.Sprintf("%s: uninstall %s %s: %v", ed.Name, rec.Name, rec.Version, err)
		return psFailedResult(psResultItem(ed, rec.Name), ed, rec.Name, msg, false), errors.New(msg)
	}
	sdkChanges := []sdk.Change{{
		Kind:    psModuleChangeKind,
		Action:  "uninstall",
		Name:    rec.Name,
		Version: rec.Version,
		Detail:  map[string]any{"edition": ed.Name, "scope": psScopeCurrentUser},
	}}
	return psModuleResult(ed, rec.Name, rec.Version, "", "", sdk.StatusRemoved, sdkChanges, false), nil
}

func (p *ShellPlugin) runPSModulesRemove(ctx context.Context, req psModulesRequest, editions []powershell.Edition, state *psModuleState, changes *sdk.Changes, dryRun bool) ([]sdk.Result, error) {
	targetSet := make(map[string]bool, len(req.targets))
	for _, t := range req.targets {
		targetSet[strings.ToLower(t)] = true
	}
	var results []sdk.Result
	var errs []error
	for _, ed := range editions {
		edRes, edErrs := removeModulesForEdition(ctx, ed, req.targets, targetSet, state, changes, dryRun)
		results = append(results, edRes...)
		errs = append(errs, edErrs...)
	}
	if len(results) == 0 && len(errs) == 0 {
		changes.Note("No DevEx-managed PowerShell modules to remove.")
		data, _ := json.Marshal(map[string]any{"action": psActionRemove, "dry_run": dryRun})
		results = append(results, sdk.Result{Item: psModulesCommand, Status: sdk.StatusNotInstalled, Data: data})
	}
	if len(errs) > 0 {
		return results, errors.Join(errs...)
	}
	return results, nil
}

func removeModulesForEdition(ctx context.Context, ed powershell.Edition, targets []string, targetSet map[string]bool, state *psModuleState, changes *sdk.Changes, dryRun bool) ([]sdk.Result, []error) {
	edKey := psEditionKey(ed)
	toRemove := selectOwnedToRemove(state.ownedForEdition(edKey), targetSet)
	if len(toRemove) == 0 {
		return reportUnmanagedTargets(ed, targets, nil, changes, dryRun), nil
	}
	if isBlockingModulePolicy(ed.Policy) {
		msg := modulePolicyError(ed)
		recordRefusal(changes, ed.Name, msg)
		return []sdk.Result{psFailedResult(ed.Name, ed, "", msg, dryRun)}, []error{errors.New(msg)}
	}
	userRoot, local, err := listLocalModules(ctx, ed, collectInspectionNames(nil, toRemove))
	if err != nil {
		recordRefusal(changes, ed.Name, err.Error())
		return []sdk.Result{psFailedResult(ed.Name, ed, "", err.Error(), dryRun)}, []error{err}
	}
	if err := settlePSPending(ed, userRoot, local, state, changes, dryRun); err != nil {
		return nil, []error{err}
	}
	var results []sdk.Result
	var errs []error
	for _, rec := range slices.Backward(toRemove) {
		if state.findIndex(rec.Edition, rec.Name, rec.Version) < 0 {
			continue
		}
		res, rmErr := executeOneRemoval(ctx, ed, userRoot, local, rec, state, changes, dryRun)
		results = append(results, res)
		if rmErr != nil {
			errs = append(errs, rmErr)
		}
	}
	results = append(results, reportUnmanagedTargets(ed, targets, toRemove, changes, dryRun)...)
	return results, errs
}

func selectOwnedToRemove(owned []psModuleRecord, targetSet map[string]bool) []psModuleRecord {
	var out []psModuleRecord
	for _, rec := range owned {
		if len(targetSet) == 0 || targetSet[strings.ToLower(rec.Name)] {
			out = append(out, rec)
		}
	}
	return out
}

func reportUnmanagedTargets(ed powershell.Edition, targets []string, removed []psModuleRecord, changes *sdk.Changes, dryRun bool) []sdk.Result {
	var results []sdk.Result
	for _, name := range targets {
		if slices.ContainsFunc(removed, func(r psModuleRecord) bool { return strings.EqualFold(r.Name, name) }) {
			continue
		}
		changes.Note(fmt.Sprintf("%s: %s is not managed by DevEx; left unchanged", ed.Name, name))
		results = append(results, psModuleResult(ed, name, "", "", "", sdk.StatusNotInstalled, nil, dryRun))
	}
	return results
}

func recordRefusal(changes *sdk.Changes, target, reason string) {
	_ = changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionPackage,
		Target: target,
		Scope:  sdk.ScopeUser,
		Detail: "fail: " + reason,
	}, nil)
}

func psResultItem(ed powershell.Edition, moduleName string) string {
	if moduleName == "" {
		return ed.Name
	}
	return ed.Name + "/" + moduleName
}

func formatSpecLabel(spec psModuleSpec) string {
	if spec.Version != "" {
		return spec.Name + " " + spec.Version
	}
	return spec.Name
}

func isValidHTTPURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Host != "" && (parsed.Scheme == "https" || parsed.Scheme == "http")
}

func psModuleResult(ed powershell.Edition, name, version, repo, galleryURL string, status sdk.ResultStatus, changes []sdk.Change, dryRun bool) sdk.Result {
	data, _ := json.Marshal(psModuleResultData{
		Edition:    ed.Name,
		Module:     name,
		Version:    version,
		Scope:      psScopeCurrentUser,
		Repository: repo,
		GalleryURL: galleryURL,
		DryRun:     dryRun,
	})
	return sdk.Result{
		Item:    psResultItem(ed, name),
		Status:  status,
		Version: version,
		Changes: changes,
		Data:    data,
	}
}

func psFailedResult(item string, ed powershell.Edition, name, reason string, dryRun bool) sdk.Result {
	data, _ := json.Marshal(psModuleResultData{
		Edition: ed.Name,
		Module:  name,
		Scope:   psScopeCurrentUser,
		Error:   reason,
		DryRun:  dryRun,
	})
	return sdk.Result{
		Item:   item,
		Status: sdk.StatusFailed,
		Error:  reason,
		Data:   data,
	}
}
