package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func extractRepoURL(items []YumItem, settings YumSettings) (string, error) {
	var values []string
	for _, item := range items {
		if item.URL != "" {
			values = append(values, item.URL)
			continue
		}
		values = append(values, item.effectivePackages()...)
	}
	if len(values) == 0 && settings.URL != "" {
		values = append(values, settings.URL)
	}
	if len(values) != 1 {
		return "", fmt.Errorf("add-repository requires exactly one argument")
	}
	return values[0], nil
}

func validateRepoURL(value string) error {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		!strings.HasSuffix(u.Path, ".repo") || strings.ContainsAny(value, "\r\n\t ") {
		return fmt.Errorf("invalid repository source: expected HTTPS .repo URL")
	}
	return nil
}

func (p *YumPlugin) handleAddRepository(ctx context.Context, cc *sdk.CommandContext, items []YumItem, settings YumSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	value, err := extractRepoURL(items, settings)
	if err != nil {
		return nil, err
	}
	if err := validateRepoURL(value); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.ShownOperand(value), Status: sdk.StatusPlanned}}, nil
	}
	if _, err := p.backend(); err != nil {
		return nil, err
	}
	if _, err := p.lookPath("yum-config-manager"); err != nil {
		return nil, fmt.Errorf("yum-config-manager not found on PATH; install yum-utils and retry")
	}
	if err := sdk.ExecCommandWithContext(ctx, true, "yum-config-manager", "--add-repo", value); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.ShownOperand(value), Status: sdk.StatusInstalled}}, nil
}
