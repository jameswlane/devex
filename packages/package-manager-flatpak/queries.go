package main

import (
	"context"
	"encoding/json"
	"fmt"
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

	issues := []string{}
	var output string
	var err error
	if target, ok := newInstallationChooser(cc, settings).chooseForInfo(ctx, items[0].Options, name); ok {
		output, err = target.output(ctx, "info", string(target), name)
	} else {
		output, err = outputAsInvokingUser(ctx, "info", name)
	}
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Flatpak repository status for %s", name))
	} else if strings.Contains(output, "Origin:") && !strings.Contains(output, "flathub") {
		issues = append(issues, fmt.Sprintf("Flatpak package %s not from official Flathub repository", name))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: name, Status: sdk.StatusPlanned, Data: data}}, nil
}
