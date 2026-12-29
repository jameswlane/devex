package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func getApkDependents(ctx context.Context, packageName string) ([]string, error) {
	cmd := sdk.NewCommandContext(ctx, "apk", "info", "--rdepends", packageName)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get APK dependents: %w", err)
	}

	var dependents []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasSuffix(line, " is required by:") {
			dependents = append(dependents, line)
		}
	}

	return dependents, nil
}
