package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "pacman", "-Qi", packageName)
	output, err := cmd.Output()
	if err != nil {
		cmd = sdk.NewCommandContext(ctx, "yay", "-Qi", packageName)
		_, err = cmd.Output()
		if err == nil {
			issues = append(issues, fmt.Sprintf("Package %s installed from AUR (user repository)", packageName))
		} else {
			issues = append(issues, fmt.Sprintf("Failed to check repository status for %s", packageName))
		}
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "Repository") {
		if !strings.Contains(outputStr, "core") &&
			!strings.Contains(outputStr, "extra") &&
			!strings.Contains(outputStr, "community") &&
			!strings.Contains(outputStr, "multilib") {
			issues = append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName))
		}
	}

	return issues, nil
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "pacman", "-Qu", packageName)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || strings.TrimSpace(string(exitErr.Stderr)) != "" {
			issues = append(issues, fmt.Sprintf("Failed to check updates for %s", packageName))
		}
		return issues, nil
	}
	if strings.TrimSpace(string(output)) != "" {
		issues = append(issues, fmt.Sprintf("Updates available for %s", packageName))
	}

	return issues, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	out, err := sdk.NewCommandContext(ctx, "pacman", "-Qi", name).Output()
	return []string{string(out)}, err
}

func getPacmanDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "pacman", "-Qi", packageName)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get Pacman info: %w", err)
	}

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "Required By") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				deps := strings.TrimSpace(parts[1])
				if deps == "None" {
					return []string{}, nil
				}
				return strings.Fields(deps), nil
			}
		}
	}

	return []string{}, nil
}

func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	output, err := sdk.NewCommandContext(ctx, "pacman", "-Qtdq").Output()
	if err != nil && sdk.ExitStatus(err) != 1 {
		return nil, err
	}
	orphans := strings.Fields(string(output))
	if len(orphans) == 0 {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusNotInstalled}}, nil
	}
	args := append([]string{"-Rs", "--noconfirm", "--"}, orphans...)
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "pacman", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
