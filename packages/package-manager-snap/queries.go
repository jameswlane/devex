package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func repositoryStatus(ctx context.Context, packageName string) ([]string, error) {
	// Snap marks a verified publisher with "**" instead of "✓" when its output
	// isn't a terminal, unless it is asked for Unicode. It also says "no snap
	// found" when its service is down, so that is no answer here.
	output, _, err := sdk.RunQuery(ctx, "snap", "info", "--unicode=always", packageName)
	if err != nil {
		return nil, err
	}
	if strings.Contains(output, "publisher:") && !strings.Contains(output, "✓") {
		return []string{fmt.Sprintf("Snap package %s from unverified publisher", packageName)}, nil
	}
	return nil, nil
}
