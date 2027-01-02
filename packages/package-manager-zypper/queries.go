package main

import (
	"cmp"
	"context"
	"encoding/xml"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

func handleRepositoryStatus(ctx context.Context, _ *sdk.CommandContext, name string, item ZypperItem, settings ZypperSettings) ([]string, error) {
	sel, err := parseSelection([]ZypperItem{item}, settings)
	if err != nil {
		return nil, err
	}
	return repositoryStatus(ctx, sel.kind, bareName(name), item.RepoID)
}

// byName runs query for the requested package without its version relation.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, spec string) ([]string, error) {
		return query(ctx, bareName(spec))
	}
}

// Query the installed RPM, since zypper info can show an upgrade candidate.
// Patterns have no RPM of the same name.
func installedVendor(ctx context.Context, kind, name string) (string, error) {
	var vendor string
	var err error
	if kind == kindPattern {
		var output string
		output, _, err = sdk.RunQuery(ctx, "zypper", "--non-interactive", "--no-refresh", "info", "--type", kind, name)
		vendor = sdk.InfoField(output, "Vendor")
	} else {
		vendor, _, err = sdk.RunQuery(ctx, "rpm", "-q", "--qf", `%{VENDOR}\n`, "--", name)
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(vendor) == "" {
		return "", fmt.Errorf("no installed vendor reported for %s", name)
	}
	return strings.ToLower(strings.TrimSpace(vendor)), nil
}

func repositoryStatus(ctx context.Context, kind, packageName, declared string) ([]string, error) {
	vendor, err := installedVendor(ctx, kind, packageName)
	if err != nil {
		return nil, err
	}
	switch vendor {
	case "opensuse", "suse", "suse llc", "suse llc <https://www.suse.com/>":
		return nil, nil
	}
	if exactName.MatchString(declared) && strings.Trim(declared, "0123456789") != "" {
		found, err := inRepository(ctx, kind, packageName, declared)
		if err != nil || found {
			return nil, err
		}
	}
	return []string{fmt.Sprintf("Package %s may be from non-official repository", packageName)}, nil
}

// --repo accepts a display name too. Require the enabled alias first, and
// --details so a different version of the package cannot satisfy the query.
func inRepository(ctx context.Context, kind, name, alias string) (bool, error) {
	output, _, err := sdk.RunQuery(ctx, "zypper", "--non-interactive", "--no-refresh", "--xmlout", "repos")
	if err != nil {
		return false, err
	}
	var list struct {
		Repos []struct {
			Alias   string `xml:"alias,attr"`
			Enabled bool   `xml:"enabled,attr"`
		} `xml:"repo-list>repo"`
	}
	if err := xml.Unmarshal([]byte(output), &list); err != nil {
		return false, fmt.Errorf("read zypper repositories: %w", err)
	}
	for _, repo := range list.Repos {
		if !repo.Enabled || repo.Alias != alias {
			continue
		}
		result, _, err := sdk.RunQuery(ctx, "zypper", "--non-interactive", "--no-refresh", "search", "--installed-only", "--details", "--match-exact", "--type", kind, "--repo", alias, "--", name)
		switch sdk.ExitStatus(err) {
		case 3, exitNotFound:
			return false, nil
		case 0:
			if !slices.Contains(tableNames(result), name) {
				return false, fmt.Errorf("zypper did not report an installed version of %s", name)
			}
			return true, nil
		default:
			return false, err
		}
	}
	return false, nil
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	output, stderr, err := sdk.RunQuery(ctx, "zypper", "list-patches", "--category", "security")
	if err == nil && strings.Contains(stderr, "Problem loading data from") {
		err = fmt.Errorf("zypper list-patches could not read every repository: %s", strings.Join(strings.Fields(stderr), " "))
	}
	affected, searchErr := anyPatchFor(ctx, tableNames(output), packageName)
	err = cmp.Or(err, searchErr)
	if affected {
		return []string{fmt.Sprintf("Security patches available for %s", packageName)}, err
	}
	return nil, err
}

// anyPatchFor reports whether one of the needed patches updates the package.
// list-patches names patches, not packages, but a patch conflicts with the
// older versions of every package it updates, and zypper can search for that.
func anyPatchFor(ctx context.Context, needed []string, packageName string) (bool, error) {
	if len(needed) == 0 {
		return false, nil
	}
	output, _, err := sdk.RunQuery(ctx, "zypper", "--no-refresh", "search", "--type", "patch", "--match-exact", "--conflicts", packageName)
	if sdk.ExitStatus(err) == exitNotFound {
		return false, nil
	}
	return slices.ContainsFunc(tableNames(output), func(patch string) bool {
		return slices.Contains(needed, patch)
	}), err
}

// tableNames returns the Name column of a zypper table printed in English.
func tableNames(output string) []string {
	var names []string
	column := -1
	for _, line := range strings.Split(output, "\n") {
		cells := strings.Split(line, "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if column < 0 {
			column = slices.Index(cells, "Name")
		} else if column < len(cells) && cells[column] != "" {
			names = append(names, cells[column])
		}
	}
	return names
}

func getZypperDependents(ctx context.Context, packageName string) ([]string, error) {
	output, _, err := sdk.RunQuery(ctx, "zypper", "search", "--installed-only", "--match-exact", "--requires", packageName)
	if err != nil {
		return rpm.Dependents(ctx, packageName, err)
	}

	var dependents []string
	lines := strings.Split(output, "\n")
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

// handleAutoremove removes what "zypper packages" calls unneeded: packages
// that were installed for another one, which is gone. "zypper remove" can't
// look for those itself.
func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []ZypperItem, _ ZypperSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	output, _, err := sdk.RunQuery(ctx, "zypper", "--no-refresh", "packages", "--unneeded")
	if err != nil {
		return nil, err
	}
	unneeded := tableNames(output)
	if len(unneeded) == 0 {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusNotInstalled}}, nil
	}
	args := append([]string{"remove", "--clean-deps", "-y", "--"}, unneeded...)
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "zypper", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
