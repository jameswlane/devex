package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRepositoryStatus reports problems with where one package comes from.
// It is not an sdk package query, because those do not receive the item, whose
// cask or formula field decides which of two same-named packages is meant.
func (p *BrewPlugin) handleRepositoryStatus(ctx context.Context, _ *sdk.CommandContext, items []BrewItem, settings BrewSettings) ([]sdk.Result, error) {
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
	selector, err := resolveSelector(items[0], settings)
	if err != nil {
		return nil, err
	}
	issues := repositoryStatus(ctx, selector, name)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: name, Status: sdk.StatusPlanned, Data: data}}, nil
}

func repositoryStatus(ctx context.Context, selector, packageName string) []string {
	issues := []string{}

	cmd := sdk.NewCommandContext(ctx, "brew", selectionArgs("info", selector, []string{packageName})...)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Homebrew repository status for %s", packageName))
		return issues
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "From: ") {
		if strings.Contains(outputStr, "/") && !strings.Contains(outputStr, "homebrew/core") && !strings.Contains(outputStr, "homebrew/cask") {
			issues = append(issues, fmt.Sprintf("Package %s installed from third-party tap", packageName))
		}
	}

	return issues
}
