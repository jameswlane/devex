package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	var issues []string

	cmd := sdk.NewCommandContext(ctx, "yum", "info", packageName)
	output, err := cmd.Output()
	if err != nil {
		issues = append(issues, fmt.Sprintf("Failed to check %s repository status for %s", "YUM", packageName))
		return issues, nil
	}

	outputStr := string(output)
	if strings.Contains(outputStr, "From repo") {
		if !strings.Contains(outputStr, "fedora") &&
			!strings.Contains(outputStr, "updates") &&
			!strings.Contains(outputStr, "rhel") &&
			!strings.Contains(outputStr, "centos") &&
			!strings.Contains(outputStr, "base") {
			if strings.Contains(outputStr, "epel") {
				issues = append(issues, fmt.Sprintf("Package %s installed from EPEL (third-party repository)", packageName))
			} else {
				issues = append(issues, fmt.Sprintf("Package %s may be from non-official repository", packageName))
			}
		}
	}

	return issues, nil
}
