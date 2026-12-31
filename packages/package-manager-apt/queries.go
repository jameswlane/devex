package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// splitRequest separates the version from a name=version request. A /release
// suffix only tells APT where to install from, so it is dropped.
func splitRequest(pkg string) (name, version string) {
	name, version, _ = strings.Cut(pkg, "=")
	name, _, _ = strings.Cut(name, "/")
	return name, version
}

func bareName(pkg string) string {
	name, _ := splitRequest(pkg)
	return name
}

// byName runs query for the requested package without its version or release.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, pkg string) ([]string, error) {
		return query(ctx, bareName(pkg))
	}
}

// upgradable looks for the package itself in `apt list --upgradable` output,
// whose lines read "name/suite,suite version arch [upgradable from: version]".
func upgradable(output, pkg string) (found, security bool) {
	name, arch, _ := strings.Cut(pkg, ":")
	for _, line := range strings.Split(output, "\n") {
		listed, rest, ok := strings.Cut(line, "/")
		fields := strings.Fields(rest)
		if !ok || listed != name || len(fields) < 3 || (arch != "" && fields[2] != arch) {
			continue
		}
		found = true
		security = security || strings.Contains(fields[0], "security")
	}
	return found, security
}

// listUpgradable asks APT for name without its architecture, which apt list
// does not accept.
func listUpgradable(ctx context.Context, pkg string) ([]byte, error) {
	name, _, _ := strings.Cut(pkg, ":")
	return sdk.NewCommandContext(ctx, "apt", "list", "--upgradable", name).Output()
}

// installedSources returns the sources of the installed version, which "***"
// marks in apt-cache policy output. Another version can come from elsewhere.
// When no source has the installed version any more, it returns the whole output.
func installedSources(policy string) string {
	_, installed, _ := strings.Cut(policy, "\n *** ")
	var sources []string
	for i, line := range strings.Split(installed, "\n") {
		if i > 0 && !strings.HasPrefix(line, "       ") {
			break // the next version
		}
		if strings.Contains(line, "://") || strings.Contains(line, " file:") {
			sources = append(sources, line)
		}
	}
	if len(sources) == 0 {
		return policy
	}
	return strings.Join(sources, "\n")
}

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "apt-cache", "policy", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check APT repository status for %s", packageName))
		return issues, nil //nolint:nilerr // the issue list reports the failure
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "*** ") {
		// Package is installed, check if it's from official repos
		outputStr = installedSources(outputStr)
		if !strings.Contains(outputStr, "ubuntu.com") &&
			!strings.Contains(outputStr, "debian.org") {
			if strings.Contains(outputStr, "ppa.launchpad") { // .net or content.net
				issues = append(issues, fmt.Sprintf("Package %s installed from PPA (third-party repository)", packageName))
			} else {
				issues = append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName))
			}
		}
	}
	output, err = listUpgradable(ctx, packageName)
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check available updates for %s", packageName))
	} else if found, _ := upgradable(string(output), packageName); found {
		issues = append(issues, fmt.Sprintf("Package %s has available updates", packageName))
	}

	return issues, nil
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	output, err := listUpgradable(ctx, packageName)
	failed := err != nil
	if _, security := upgradable(string(output), packageName); err == nil && security {
		issues = append(issues, fmt.Sprintf("Security update available for %s", packageName))
	}
	cmd := sdk.NewCommandContext(ctx, "apt", "list", "--upgradable")
	output, err = cmd.Output()
	if found, _ := upgradable(string(output), packageName); err == nil && found {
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
