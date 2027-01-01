package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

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
