package main

import (
	"context"
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "yum", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check %s repository status for %s", "YUM", packageName))
		return issues, nil //nolint:nilerr // the issue list reports the failure
	}

	return rpm.RepositoryIssues(packageName, string(output)), nil
}
