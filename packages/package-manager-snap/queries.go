package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "snap", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check Snap repository status for %s", packageName))
		return issues, nil //nolint:nilerr // the issue list reports the failure
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "publisher:") {
		if !strings.Contains(outputStr, "✓") {
			issues = append(issues, fmt.Sprintf("Snap package %s from unverified publisher", packageName))
		}
	}

	return issues, nil
}
