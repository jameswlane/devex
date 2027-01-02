package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// officialRepository matches Arch Linux's own repositories.
var officialRepository = regexp.MustCompile(`^(?:core|extra|community|multilib)(?:-testing|-staging)?$|^testing$`)

// byName runs query for the requested package without its repository or version
// relation.
func byName(query func(context.Context, string) ([]string, error)) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, pkg string) ([]string, error) {
		return query(ctx, bareName(pkg))
	}
}

// repositoryStatus says when the installed package is not in one of Arch
// Linux's repositories. Pacman does not record where a package came from, so
// this asks which repository has it now.
func repositoryStatus(ctx context.Context, request string) ([]string, error) {
	packageName := bareName(request)
	var declared string
	if repo, _, ok := strings.Cut(request, "/"); ok {
		declared = repo
	}
	installed, _, err := sdk.RunQuery(ctx, "pacman", "-Qi", packageName)
	if err != nil {
		return nil, err
	}
	// The request can be something that the installed package provides.
	name := cmp.Or(infoField(installed, "Name"), packageName)
	info, stderr, err := sdk.RunQuery(ctx, "pacman", "-Si", name)
	// A missing package database gives the same message, after a warning.
	if sdk.ExitStatus(err) == 1 && strings.TrimSpace(stderr) == fmt.Sprintf("error: package '%s' was not found", name) {
		return []string{fmt.Sprintf("Package %s is not in a configured repository (AUR or manual install)", packageName)}, nil
	}
	if err != nil {
		return nil, err
	}
	if repository := infoField(info, "Repository"); !officialRepository.MatchString(repository) && (declared == "" || repository != declared) {
		return []string{fmt.Sprintf("Package %s may be from non-official repository", packageName)}, nil
	}
	return nil, nil
}

// infoField returns a field of the first package in "pacman -Qi" or "-Si"
// output.
func infoField(info, field string) string {
	for line := range strings.Lines(info) {
		if label, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(label) == field {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func securityUpdates(ctx context.Context, packageName string) ([]string, error) {
	output, stderr, err := sdk.RunQuery(ctx, "pacman", "-Qu", packageName)
	if sdk.ExitStatus(err) == 1 && strings.TrimSpace(stderr) == "" {
		return nil, nil // no updates
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(output) != "" {
		return []string{fmt.Sprintf("Updates available for %s", packageName)}, nil
	}
	return nil, nil
}

func packageInfo(ctx context.Context, name string) ([]string, error) {
	info, _, err := sdk.RunQuery(ctx, "pacman", "-Qi", name)
	if err != nil {
		return nil, err
	}
	return []string{info}, nil
}

func getPacmanDependents(ctx context.Context, packageName string) ([]string, error) {
	info, _, err := sdk.RunQuery(ctx, "pacman", "-Qi", packageName)
	if err != nil {
		return nil, err
	}
	names := infoField(info, "Required By")
	if names == "None" {
		return nil, nil
	}
	return strings.Fields(names), nil
}

func handleAutoremove(ctx context.Context, cc *sdk.CommandContext, items []PacmanItem, _ PacmanSettings) ([]sdk.Result, error) {
	if len(items) > 0 {
		return nil, fmt.Errorf("autoremove accepts no packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusPlanned}}, nil
	}
	output, stderr, err := sdk.RunQuery(ctx, "pacman", "-Qtdq")
	// Pacman exits 1 without a message when there are no orphans.
	if err != nil && (sdk.ExitStatus(err) != 1 || strings.TrimSpace(stderr) != "") {
		return nil, err
	}
	orphans := strings.Fields(output)
	if len(orphans) == 0 {
		return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusNotInstalled}}, nil
	}
	args := append([]string{"-Rs", "--noconfirm", "--"}, orphans...)
	if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, "pacman", args...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.CommandAutoremove, Status: sdk.StatusRemoved}}, nil
}
