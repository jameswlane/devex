package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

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

func (plan *psEditionPlan) deferChecks(specs []psModuleSpec) {
	for _, spec := range specs {
		plan.pending[strings.ToLower(spec.Name)] = true
	}
}

func planApplyForEdition(ctx context.Context, req psModulesRequest, ed powershell.Edition, state *psModuleState, changes *sdk.Changes, dryRun bool, configured map[string]psModuleSpec) *psEditionPlan {
	plan := &psEditionPlan{
		dryRun:     dryRun,
		edition:    ed,
		skipped:    make(map[string]string),
		pending:    make(map[string]bool),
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
		if dryRun && errors.Is(err, context.DeadlineExceeded) {
			plan.deferChecks(req.modules)
			return plan
		}
		plan.policyErr = err.Error()
		return plan
	}
	plan.userRoot = userRoot
	plan.local = local
	if err := settlePSPending(ed, userRoot, local, state, changes, dryRun); err != nil {
		plan.policyErr = err.Error()
		return plan
	}

	plan.removals = findDroppedOwned(state.ownedForEdition(edKey), configured, local)
	plan.needed = classifyConfiguredModules(req.modules, local, plan)
	return plan
}

func (plan *psEditionPlan) resolveGallery(ctx context.Context, req psModulesRequest, state *psModuleState, configured map[string]psModuleSpec) {
	if len(plan.needed) == 0 {
		return
	}
	if plan.dryRun && ctx.Err() != nil {
		plan.deferChecks(plan.needed)
		return
	}
	if checkEditionRepoForInstall(ctx, plan.edition, req.repository, plan) {
		resolveNeededModules(ctx, req, plan, state, configured, plan.needed)
	}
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
		if plan.dryRun && errors.Is(err, context.DeadlineExceeded) {
			plan.deferChecks(plan.needed)
			return false
		}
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
	for i, spec := range needed {
		if plan.dryRun && ctx.Err() != nil {
			plan.deferChecks(needed[i:])
			break
		}
		resolveOneNeededModule(ctx, req.repository, plan, state, spec)
	}
	depsByModule := make(map[string][]string)
	refused := make(map[string]string)
	for key, inst := range plan.installs {
		deps, err := checkModuleDependencies(ctx, plan, inst, configured)
		if err != nil {
			if plan.dryRun && errors.Is(err, context.DeadlineExceeded) {
				plan.pending[key] = true
				delete(plan.installs, key)
				continue
			}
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
	// Dependencies precede dependants, so pending checks propagate in one pass.
	plan.installOrder = slices.DeleteFunc(plan.installOrder, func(key string) bool {
		for _, dep := range depsByModule[key] {
			if plan.pending[dep] {
				plan.pending[key] = true
				delete(plan.installs, key)
				return true
			}
		}
		return false
	})
}

func resolveOneNeededModule(ctx context.Context, repo string, plan *psEditionPlan, state *psModuleState, spec psModuleSpec) {
	ed := plan.edition
	key := strings.ToLower(spec.Name)
	found, err := queryFindModule(ctx, plan, spec, repo)
	if err != nil {
		if plan.dryRun && errors.Is(err, context.DeadlineExceeded) {
			plan.pending[key] = true
			return
		}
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
		case plan.pending[key], installing && (dep.version == "" || samePSVersion(have, dep.version)), listed && !installed:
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
