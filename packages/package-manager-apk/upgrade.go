package main

import (
	"context"
	"errors"
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Aliases and overlapping items share one upgrade and one verification per
// real package. Keep each item's targets separately to preserve request order.
type apkUpgradeTarget struct {
	before  apkVersion
	changed bool
	err     error
}

func upgradeNamedAPKPackages(ctx context.Context, items []APKItem, packages []string, offline bool) ([]sdk.Result, error) {
	installed := make(map[string]apkVersion, len(packages))
	for _, pkg := range packages {
		version, err := installedAPKVersion(ctx, pkg)
		if err != nil {
			return nil, err
		}
		installed[pkg] = version
	}

	var names []string
	targets := make(map[string]*apkUpgradeTarget)
	byItem := make([][]*apkUpgradeTarget, len(items))
	for i, item := range items {
		for _, version := range installedItemPackages(item, installed) {
			target := targets[version.name]
			if target == nil {
				target = &apkUpgradeTarget{before: version}
				targets[version.name] = target
				names = append(names, version.name)
			}
			byItem[i] = append(byItem[i], target)
		}
	}

	// An empty operand list would upgrade the entire system.
	var batchErr error
	var failures []error
	if len(names) > 0 {
		batchErr = runAPKUpgrade(ctx, offline, false, names)
	}
	if batchErr != nil {
		failures = append(failures, batchErr)
	} else {
		for _, name := range names {
			target := targets[name]
			target.changed, target.err = verifyAPKUpgrade(ctx, target.before)
			if target.err != nil {
				failures = append(failures, target.err)
			}
		}
	}

	results := make([]sdk.Result, len(items))
	for i, item := range items {
		results[i] = apkUpgradeResult(item.itemID(), byItem[i], batchErr)
	}
	return results, errors.Join(failures...)
}

// A partially installed item contributes no operands, even for packages
// encountered before its first missing package.
func installedItemPackages(item APKItem, installed map[string]apkVersion) []apkVersion {
	var versions []apkVersion
	seen := make(map[string]bool)
	for _, pkg := range item.effectivePackages() {
		version := installed[pkg]
		if version.name == "" {
			return nil
		}
		if !seen[version.name] {
			versions = append(versions, version)
			seen[version.name] = true
		}
	}
	return versions
}

// apk upgrade exits zero even if another package must be upgraded alongside
// this one. Check for a newer version before claiming it was already current.
func verifyAPKUpgrade(ctx context.Context, before apkVersion) (bool, error) {
	after, err := installedAPKVersion(ctx, before.name)
	if err != nil {
		return false, err
	}
	if after.name != before.name {
		return false, fmt.Errorf("%s is no longer installed after apk upgrade", before.name)
	}
	if after.version != before.version {
		return true, nil
	}
	available, err := availableAPKVersion(ctx, before)
	if err != nil {
		return false, err
	}
	if available != "" {
		return false, fmt.Errorf("apk kept %s at %s (available %s), usually because another package must be upgraded with it", before.name, before.version, available)
	}
	return false, nil
}

func apkUpgradeResult(id string, targets []*apkUpgradeTarget, batchErr error) sdk.Result {
	if len(targets) == 0 {
		return sdk.Result{Item: id, Status: sdk.StatusNotInstalled}
	}
	if batchErr != nil {
		return sdk.Result{Item: id, Status: sdk.StatusFailed, Error: batchErr.Error()}
	}
	result := sdk.Result{Item: id, Status: sdk.StatusAlreadyInstalled}
	var changed []string
	var failures []error
	for _, target := range targets {
		if target.err != nil {
			failures = append(failures, target.err)
		} else if target.changed {
			changed = append(changed, target.before.name)
		}
	}
	if len(changed) > 0 {
		result.Status = sdk.StatusUpgraded
		result.Changes = apkPackageChanges(changed, "upgraded")
	}
	if err := errors.Join(failures...); err != nil {
		result.Status = sdk.StatusFailed
		result.Error = err.Error()
	}
	return result
}
