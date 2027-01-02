package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

func repositoryStatus(ctx context.Context, _ *sdk.CommandContext, name string, item DnfItem, settings DnfSettings) ([]string, error) {
	// --cacheonly reads the system metadata cache. A non-root status check
	// would otherwise download full repository metadata into its own cache.
	pkg, err := queryName(name)
	if err != nil {
		return nil, err
	}
	return rpm.RepositoryStatus(ctx, pkg, "dnf", []string{"--cacheonly"}, cmp.Or(item.RepoID, settings.RepoID))
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	major, err := dnfMajorVersion(ctx)
	if err != nil {
		return nil, err
	}
	name, err := installedName(ctx, packageName)
	if err != nil {
		return nil, err
	}
	args := []string{"--cacheonly", "updateinfo", "list", "security", name}
	if major == "5" {
		args = []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=" + name}
	}
	output, _, err := sdk.RunQuery(ctx, "dnf", args...)
	if err != nil {
		return nil, err
	}
	if listsAdvisory(output, name) {
		return []string{fmt.Sprintf("Security updates available for %s", packageName)}, nil
	}
	return nil, nil
}

// installedName returns the name RPM records for a request that can also carry
// a version or an architecture, such as git-2.47.3 or git.x86_64. It returns
// the request itself when RPM has no such package.
func installedName(ctx context.Context, pkg string) (string, error) {
	output, stderr, err := sdk.RunQuery(ctx, "rpm", "-q", "--queryformat", `%{NAME}\n`, "--", pkg)
	if sdk.ExitStatus(err) == 1 && strings.Contains(output, "is not installed") && strings.TrimSpace(stderr) == "" {
		return pkg, nil
	}
	if err != nil {
		return "", err
	}
	if fields := strings.Fields(output); len(fields) > 0 {
		return fields[0], nil
	}
	return pkg, nil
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

func getDnfDependents(ctx context.Context, packageName string) ([]string, error) {
	output, _, err := sdk.RunQuery(ctx, "dnf", "repoquery", "--installed", "--whatrequires", packageName, "--queryformat", `%{name}\n`)
	if err != nil {
		return rpm.Dependents(ctx, packageName, err)
	}
	return rpm.UniqueLines(output), nil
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
