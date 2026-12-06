package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func (p *RpmPlugin) checkSingleInstalled(ctx context.Context, pkg string) (bool, error) {
	// rpm prints "package X is not installed" as a translated notice on
	// stdout, so pin the C locale and inspect stdout to recognise it. A
	// failed database open prints the same notice, plus "error:" on stderr.
	var stdout, stderr bytes.Buffer
	err := p.runWithIO(ctx, sdk.CommandIsInstalled, io.MultiWriter(os.Stdout, &stdout), io.MultiWriter(os.Stderr, &stderr), []string{"LC_ALL=C"}, "--query", pkg)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		if rpmPackageAbsent(pkg, err, stdout.String(), stderr.String()) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check installation status of %s: %w", pkg, err)
	}
	return true, nil
}

func (p *RpmPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []RpmItem, _ RpmSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := collectRPMItems(items); err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("rpm is not available on this system; this plugin requires an RPM-based distribution")
	}

	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		allInstalled := true
		for _, pkg := range item.effectivePackages() {
			installed, err := p.checkSingleInstalled(ctx, pkg)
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

func rpmPackageAbsent(pkg string, err error, stdout, stderr string) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.Contains(stdout, "package "+pkg+" is not installed") && !strings.Contains(stderr, "error:")
}
