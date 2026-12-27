package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "apt-cache", "policy", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check APT repository status for %s", packageName))
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "*** ") {
		// Package is installed, check if it's from official repos
		if !strings.Contains(outputStr, "ubuntu.com") &&
			!strings.Contains(outputStr, "debian.org") &&
			!strings.Contains(outputStr, "archive.ubuntu.com") {
			if strings.Contains(outputStr, "ppa.launchpad.net") {
				issues = append(issues, fmt.Sprintf("Package %s installed from PPA (third-party repository)", packageName))
			} else {
				issues = append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName))
			}
		}
	}
	cmd = sdk.NewCommandContext(ctx, "apt", "list", "--upgradable", packageName)
	output, err = cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check available updates for %s", packageName))
	} else {
		lines := strings.Split(string(output), "\n")
		for _, line := range lines {
			if strings.Contains(line, packageName) && strings.Contains(line, "upgradable") {
				issues = append(issues, fmt.Sprintf("Package %s has available updates", packageName))
				break
			}
		}
	}

	return issues, nil
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "apt", "list", "--upgradable", packageName)
	output, err := cmd.Output()
	failed := err != nil
	if err == nil {
		lines := strings.Split(string(output), "\n")
		for _, line := range lines {
			if strings.Contains(line, packageName) && strings.Contains(line, "security") {
				issues = append(issues, fmt.Sprintf("Security update available for %s", packageName))
				break
			}
		}
	}
	cmd = sdk.NewCommandContext(ctx, "apt", "list", "--upgradable")
	output, err = cmd.Output()
	if err == nil && strings.Contains(string(output), packageName) {
		issues = append(issues, fmt.Sprintf("Updates available for %s (check if security-related)", packageName))
	}

	if failed || err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check APT security updates for %s", packageName))
	}
	return issues, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	out, err := sdk.NewCommandContext(ctx, "dpkg", "-l", name).Output()
	return []string{string(out)}, err
}

func getAptDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "apt-cache", "rdepends", "--installed", "--no-recommends", "--no-suggests", "--no-breaks", "--no-conflicts", "--no-replaces", "--no-enhances", packageName)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get APT dependents: %w", err)
	}

	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimPrefix(line, "|"))
		if line != "" && line != packageName && line != "Reverse Depends:" {
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}

func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	args := []string{"autoremove", "-y"}
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "apt", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
