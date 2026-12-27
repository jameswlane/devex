package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "zypper", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Zypper repository status for %s", packageName))
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "Repository") {
		if !strings.Contains(outputStr, "openSUSE") &&
			!strings.Contains(outputStr, "repo-oss") &&
			!strings.Contains(outputStr, "repo-non-oss") &&
			!strings.Contains(outputStr, "repo-update") {
			issues = append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName))
		}
	}

	return issues, nil
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "zypper", "list-patches", "--category", "security")
	cmd.Env = append(cmd.Environ(), "LC_ALL=C") // the load error below is translated
	var stderr bytes.Buffer
	if cmd.Stderr == nil {
		cmd.Stderr = &stderr
	} else {
		cmd.Stderr = io.MultiWriter(cmd.Stderr, &stderr)
	}
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Zypper security updates for %s", packageName))
		return issues, nil
	}
	if strings.Contains(string(output), packageName) {
		issues = append(issues, fmt.Sprintf("Security patches available for %s", packageName))
		return issues, nil
	}
	if strings.Contains(stderr.String(), "Problem loading data from") {
		issues = append(issues, fmt.Sprintf("Failed to check Zypper security updates for %s", packageName))
	}
	return issues, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	out, err := sdk.NewCommandContext(ctx, "rpm", "-qi", name).Output()
	return []string{string(out)}, err
}

func getZypperDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "zypper", "search", "--installed-only", "--match-exact", "--requires", packageName)
	output, err := cmd.Output()
	if err != nil {
		// Try rpm as fallback
		return getRpmDependents(ctx, packageName)
	}

	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Loading") || strings.Contains(line, "---") {
			continue
		}

		parts := strings.Split(line, "|")
		if len(parts) >= 2 && strings.TrimSpace(parts[0]) != "S" {
			pkgName := strings.TrimSpace(parts[1])
			if pkgName != "" && pkgName != packageName {
				dependents = append(dependents, pkgName)
			}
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

	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && !strings.Contains(line, "no package requires") {
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}

func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, _ ZypperSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	args := []string{"remove", "--clean-deps", "-y"}
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "zypper", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
