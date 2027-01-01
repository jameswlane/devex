package main

import (
	"context"
	"errors"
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

// listUpgradable says whether APT can upgrade pkg, and whether that fixes a
// security problem. It asks APT for the name without its architecture, which
// apt list does not accept.
func listUpgradable(ctx context.Context, pkg string) (found, security bool, err error) {
	name, _, _ := strings.Cut(pkg, ":")
	output, _, err := sdk.RunQuery(ctx, "apt", "list", "--upgradable", name)
	if err != nil {
		return false, false, err
	}
	found, security = upgradable(output, pkg)
	return found, security, nil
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

// repositoryStatus reports the package's source and its updates. When one of
// the two checks fails, it returns what the other found with the error.
func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string
	policy, _, policyErr := sdk.RunQuery(ctx, "apt-cache", "policy", packageName)
	if issue := sourceIssue(policy, packageName); policyErr == nil && issue != "" {
		issues = append(issues, issue)
	}
	found, _, updateErr := listUpgradable(ctx, packageName)
	if found {
		issues = append(issues, fmt.Sprintf("Package %s has available updates", packageName))
	}
	return issues, errors.Join(policyErr, updateErr)
}

// sourceIssue says when the installed version, if there is one, comes from
// somewhere other than the distribution.
func sourceIssue(policy, packageName string) string {
	if !strings.Contains(policy, "*** ") {
		return ""
	}
	sources := installedSources(policy)
	switch {
	case strings.Contains(sources, "ubuntu.com"), strings.Contains(sources, "debian.org"):
		return ""
	case strings.Contains(sources, "ppa.launchpad"): // .net or content.net
		return fmt.Sprintf("Package %s installed from PPA (third-party repository)", packageName)
	}
	return fmt.Sprintf("Package %s may be from non-official repository", packageName)
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	found, security, err := listUpgradable(ctx, packageName)
	if err != nil {
		return nil, err
	}
	var issues []string
	if security {
		issues = append(issues, fmt.Sprintf("Security update available for %s", packageName))
	}
	if found {
		issues = append(issues, fmt.Sprintf("Updates available for %s (check if security-related)", packageName))
	}
	return issues, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	info, _, err := sdk.RunQuery(ctx, "dpkg", "-l", name)
	if err != nil {
		return nil, err
	}
	return []string{info}, nil
}

func getAptDependents(ctx context.Context, packageName string) ([]string, error) {
	output, _, err := sdk.RunQuery(ctx, "apt-cache", "rdepends", "--installed", "--no-recommends", "--no-suggests", "--no-breaks", "--no-conflicts", "--no-replaces", "--no-enhances", packageName)
	if err != nil {
		return nil, err
	}

	var dependents []string
	lines := strings.Split(output, "\n")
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
