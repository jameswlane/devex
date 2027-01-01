package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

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
