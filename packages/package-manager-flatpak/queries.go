package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRepositoryStatus reports problems with where one package comes from.
// It is not an sdk package query, because those do not receive the scope.
func (f *FlatpakInstaller) handleRepositoryStatus(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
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

	args := []string{"info"}
	query := outputAsInvokingUser
	if target, ok := newInstallationChooser(cc, settings).chooseForInfo(ctx, items[0].Options, name); ok {
		args = append(args, string(target))
		query = target.output
	}
	args = append(args, name)
	output, err := query(ctx, args...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var reason string
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			reason = string(exit.Stderr)
		}
		return nil, sdk.QueryError("flatpak "+strings.Join(args, " "), reason, err)
	}
	var issues []string
	if strings.Contains(output, "Origin:") && !strings.Contains(output, "flathub") {
		issues = append(issues, fmt.Sprintf("Flatpak package %s not from official Flathub repository", name))
	}
	return sdk.QueryResult(name, issues, nil)
}
