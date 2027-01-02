package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

var rpmPackageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+_.:-]*$`)

// rpmIsInstalled reports whether the package is installed. For a URL that does
// not name its package it answers no: rpm would download the file to find out.
func rpmIsInstalled(ctx context.Context, pkg string) (bool, error) {
	if pkg = rpm.PackageOf(pkg); strings.Contains(pkg, "://") {
		return false, nil
	}
	args := []string{"-q", "--", pkg}
	relation := versionRelation.FindStringSubmatch(pkg)
	if relation != nil {
		args = []string{"-q", "--queryformat", `%{EPOCHNUM}:%{VERSION}-%{RELEASE}\n`, "--", relation[1]}
	}
	output, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", args...)
	if err == nil {
		if relation == nil {
			return true, nil
		}
		return anySatisfies(ctx, strings.Fields(output), relation[2], relation[3])
	}
	var exitErr *exec.ExitError
	// RPM uses status 1 for both missing packages and some database
	// failures. Diagnostic stderr means the query failed, not absence.
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(exitErr.Stderr) == 0 {
		return false, nil
	}
	return false, fmt.Errorf("RPM query failed for %q: %w", pkg, err)
}

func (p *DnfPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []DnfItem, _ DnfSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	packages, err := collectPackages(items)
	if err != nil {
		return nil, err
	}
	// Validate the whole request before executing any query.
	for _, pkg := range packages {
		if !validPackage(pkg) {
			return nil, fmt.Errorf("invalid RPM package name %q", sdk.ShownOperand(pkg))
		}
	}
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		for _, pkg := range item.effectivePackages() {
			installed, err := rpmIsInstalled(ctx, pkg)
			if err != nil {
				return results, err
			}
			if !installed {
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
