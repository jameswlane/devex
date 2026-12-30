package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// installedFrom finds the ID of the repository each installed package came from.
// DNF 5 writes "From repository", older versions "From repo". An ID in angle
// brackets is "<unknown>", for a package that rpm installed.
var installedFrom = regexp.MustCompile(`(?m)^From repo(?:sitory)?\s*:\s*([^\s<]\S*)`)

// officialRepository matches the repository IDs of Fedora, CentOS, RHEL, its
// rebuilds, Oracle Linux and Amazon Linux. Packages of an OS image name the
// installer or an image build instead.
var officialRepository = regexp.MustCompile(`^(?:` +
	`(?:fedora|updates|rawhide)(?:-modular|-testing|-archive|-cisco-openh264)*` +
	`|(?:c?[0-9][0-9.]*-)?(?:base|os|updates|extras|centosplus|fasttrack|cr)|baseos|appstream|extras-common` +
	`|crb|powertools|plus|devel|security|ha|highavailability|resilientstorage|nfv|rt|sap|saphana` +
	`|(?:rhel|centos|ubi|rhui|codeready-builder|amzn|amazonlinux|ol[0-9]+)(?:[-_].*|[0-9].*)?` +
	`|anaconda|[0-9a-f]{32}` +
	`)(?:-debuginfo|-debug|-source)?$`)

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

	for _, match := range installedFrom.FindAllStringSubmatch(string(output), -1) {
		switch id := strings.ToLower(match[1]); {
		case strings.Contains(id, "epel"):
			return append(issues, fmt.Sprintf("Package %s installed from EPEL (third-party repository)", packageName)), nil
		case !officialRepository.MatchString(id):
			return append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName)), nil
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

	name := installedName(ctx, packageName)
	args := []string{"--cacheonly", "updateinfo", "list", "security", name}
	if major == "5" {
		args = []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=" + name}
	}
	cmd := sdk.NewCommandContext(ctx, "dnf", args...)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check DNF security updates for %s", packageName))
		return issues, nil
	}
	if listsAdvisory(string(output), name) {
		issues = append(issues, fmt.Sprintf("Security updates available for %s", packageName))
	}

	return issues, nil
}

// installedName returns the name RPM records for a request that can also carry
// a version or an architecture, such as git-2.47.3 or git.x86_64.
func installedName(ctx context.Context, pkg string) string {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "rpm", "-q", "--queryformat", `%{NAME}\n`, "--", pkg)
	if fields := strings.Fields(output); err == nil && len(fields) > 0 {
		return fields[0]
	}
	return pkg
}

// advisoryPackage matches the name-[epoch:]version-release.arch column.
var advisoryPackage = regexp.MustCompile(`^(.+)-(?:[0-9]+:)?[^-:]+-[^-]+\.[^-.]+$`)

// listsAdvisory reports whether output has an advisory for the package name.
// DNF 4 prints a metadata line first, and lists the advisories of every
// package whichever one the query names.
func listsAdvisory(output, name string) bool {
	for _, field := range strings.Fields(output) {
		if m := advisoryPackage.FindStringSubmatch(field); m != nil && m[1] == name {
			return true
		}
	}
	return false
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
