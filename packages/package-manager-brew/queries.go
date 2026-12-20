package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "brew", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Homebrew repository status for %s", packageName))
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "From: ") {
		if strings.Contains(outputStr, "/") && !strings.Contains(outputStr, "homebrew/core") && !strings.Contains(outputStr, "homebrew/cask") {
			issues = append(issues, fmt.Sprintf("Package %s installed from third-party tap", packageName))
		}
	}

	return issues, nil
}
