package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

// handleRepositoryStatus reports problems with where one package or pattern
// comes from. Both settings and the item can select the resolvable type.
func handleRepositoryStatus(ctx context.Context, _ *sdk.CommandContext, items []ZypperItem, settings ZypperSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 1 {
		return nil, fmt.Errorf("%s requires one package", sdk.CommandRepositoryStatus)
	}
	name := items[0].ID
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("invalid package name %q", name)
	}
	sel, err := parseSelection(items, settings)
	if err != nil {
		return nil, err
	}
	issues, err := repositoryStatus(ctx, sel.kind, bareName(name), items[0].RepoID)
	return sdk.QueryResult(name, issues, err)
}

// byName runs query for the requested package without its version relation.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, spec string) ([]string, error) {
		return query(ctx, bareName(spec))
	}
}

// repositoryStatus says when the package or pattern comes from an unexpected source.
// Zypper skips a repository that it can't read, and then still describes what
// it found elsewhere, so a finding can come with an error.
func repositoryStatus(ctx context.Context, kind, packageName, declared string) ([]string, error) {
	args := []string{"info"}
	if kind == kindPattern { // zypper looks for packages unless told otherwise
		args = append(args, "--type", kind)
	}
	output, _, err := sdk.RunQuery(ctx, "zypper", append(args, packageName)...)
	switch sdk.ExitStatus(err) {
	case 0, exitReposSkipped:
	case exitNotFound:
		return []string{fmt.Sprintf("Package %s is not installed and not in an enabled repository", packageName)}, nil
	default:
		return nil, err
	}
	if officialSource(output, err != nil) {
		return nil, err
	}
	// "info" prints the display name, which can differ from the alias.
	// Ask Zypper whether the alias has the installed version. Without
	// --details the search also matches a different version of the package.
	// --repo also accepts repository numbers. Those are positions in a
	// changing list, so only pass aliases.
	if exactName.MatchString(declared) && strings.Trim(declared, "0123456789") != "" {
		_, _, searchErr := sdk.RunQuery(ctx, "zypper", "--no-refresh", "search", "--installed-only", "--details", "--match-exact", "--type", kind, "--repo", declared, "--", packageName)
		switch sdk.ExitStatus(searchErr) {
		case 0:
			return nil, err
		case 3, exitNotFound: // unknown repository or no installed match
		default:
			err = cmp.Or(err, searchErr)
		}
	}
	return []string{fmt.Sprintf("Package %s may be from non-official repository", packageName)}, err
}

// Match distribution names, including the release suffix on Leap. A vendor
// repository can mention openSUSE anywhere in its display name.
var distroRepository = regexp.MustCompile(`^(?:repo-(?:oss|non-oss|update)(?: \([0-9.]+\))?|opensuse(?:-(?:tumbleweed|leap(?:-[0-9.]+)?)-(?:oss|non-oss|update))?)$`)

// officialSource reads the vendor in "zypper info" output, or the repository
// when it names no vendor. Output without either, and a package whose own
// repository may be among the skipped ones, give no reason for a warning.
func officialSource(info string, skipped bool) bool {
	if vendor := strings.ToLower(infoField(info, "Vendor")); vendor != "" {
		return vendor == "opensuse" || vendor == "suse" || vendor == "suse llc" || vendor == "suse llc <https://www.suse.com/>"
	}
	repository := strings.ToLower(infoField(info, "Repository"))
	return repository == "" || (skipped && repository == "@system") ||
		distroRepository.MatchString(repository)
}

// infoField returns a field of "zypper info" output printed in English.
func infoField(info, field string) string {
	for line := range strings.Lines(info) {
		if label, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(label) == field {
			return strings.TrimSpace(value)
		}
	}
	return ""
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
