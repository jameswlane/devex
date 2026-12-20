package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "flatpak", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Flatpak repository status for %s", packageName))
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "Origin:") {
		if !strings.Contains(outputStr, "flathub") {
			issues = append(issues, fmt.Sprintf("Flatpak package %s not from official Flathub repository", packageName))
		}
	}

	return issues, nil
}
