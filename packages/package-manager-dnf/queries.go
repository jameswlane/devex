package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	// --cacheonly reads the system metadata cache. A non-root status check
	// would otherwise download full repository metadata into its own cache.
	cmd := sdk.NewCommandContext(ctx, "dnf", "--cacheonly", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check %s repository status for %s", "DNF", packageName))
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "From repo") {
		if !strings.Contains(outputStr, "fedora") &&
			!strings.Contains(outputStr, "updates") &&
			!strings.Contains(outputStr, "rhel") &&
			!strings.Contains(outputStr, "centos") &&
			!strings.Contains(outputStr, "base") {
			if strings.Contains(outputStr, "epel") {
				issues = append(issues, fmt.Sprintf("Package %s installed from EPEL (third-party repository)", packageName))
			} else {
				issues = append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName))
			}
		}
	}

	return issues, nil
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	major, err := dnfMajorVersion(ctx)
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check DNF security updates for %s", packageName))
		return issues, nil
	}

	args := []string{"--cacheonly", "updateinfo", "list", "security", packageName}
	if major == "5" {
		args = []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=" + packageName}
	}
	cmd := sdk.NewCommandContext(ctx, "dnf", args...)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check DNF security updates for %s", packageName))
		return issues, nil
	}
	if strings.TrimSpace(string(output)) != "" {
		issues = append(issues, fmt.Sprintf("Security updates available for %s", packageName))
	}

	return issues, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	out, err := sdk.NewCommandContext(ctx, "rpm", "-qi", name).Output()
	return []string{string(out)}, err
}

func getDnfDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "dnf", "repoquery", "--installed", "--whatrequires", packageName, "--queryformat", `%{name}\n`)
	output, err := cmd.Output()
	if err != nil {
		// Try rpm as fallback
		return getRpmDependents(ctx, packageName)
	}

	seen := make(map[string]bool)
	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && !seen[line] {
			seen[line] = true
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}

func getRpmDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "rpm", "-q", "--whatrequires", packageName, "--qf", `%{NAME}\n`)
	output, err := cmd.Output()
	if err != nil {
		if strings.Contains(string(output), "no package requires") {
			return []string{}, nil
		}
		return nil, fmt.Errorf("failed to get RPM dependents: %w", err)
	}

	seen := make(map[string]bool)
	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && !seen[line] && !strings.Contains(line, "no package requires") {
			seen[line] = true
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}

func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, _ DnfSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	args := []string{"autoremove", "-y"}
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "dnf", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
