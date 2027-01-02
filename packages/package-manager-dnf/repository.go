package main

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var (
	repositoryID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)
	coprProject  = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	dnfVersion   = regexp.MustCompile(`(?m)^(?:dnf5 version |dnf version )?([45])\.[0-9]+`)
)

func validHTTPS(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" &&
		u.User == nil && u.Fragment == "" && !strings.ContainsAny(value, "\r\n\t ")
}

func extractSingleRepoArg(command string, items []DnfItem, settings DnfSettings) (string, error) {
	var values []string
	for _, item := range items {
		switch command {
		case "add-repository":
			if item.URL != "" {
				values = append(values, item.URL)
				continue
			}
		case "enable-repository":
			if item.RepoID != "" {
				values = append(values, item.RepoID)
				continue
			}
		case "enable-copr":
			if item.Project != "" {
				values = append(values, item.Project)
				continue
			}
		case "import-key":
			if item.Key != "" {
				values = append(values, item.Key)
				continue
			}
		}
		values = append(values, item.effectivePackages()...)
	}
	if len(values) == 0 {
		switch command {
		case "add-repository":
			if settings.URL != "" {
				values = append(values, settings.URL)
			}
		case "enable-repository":
			if settings.RepoID != "" {
				values = append(values, settings.RepoID)
			}
		case "enable-copr":
			if settings.Project != "" {
				values = append(values, settings.Project)
			}
		case "import-key":
			if settings.Key != "" {
				values = append(values, settings.Key)
			}
		}
	}
	if len(values) != 1 {
		return "", fmt.Errorf("%s requires exactly one argument", command)
	}
	return values[0], nil
}

func validateRepoArg(command, value string) error {
	switch command {
	case "enable-copr":
		if !coprProject.MatchString(value) {
			return fmt.Errorf("invalid COPR project %q: expected owner/project", sdk.ShownOperand(value))
		}
	case "import-key":
		if !validHTTPS(value) && (!path.IsAbs(value) || path.Clean(value) != value || strings.ContainsAny(value, "\r\n\x00")) {
			return fmt.Errorf("invalid key source: expected HTTPS URL or absolute file path")
		}
	case "add-repository":
		u, _ := url.Parse(value)
		if !validHTTPS(value) || !strings.HasSuffix(u.Path, ".repo") {
			return fmt.Errorf("invalid repository source: expected HTTPS .repo URL")
		}
	case "enable-repository":
		if !repositoryID.MatchString(value) {
			return fmt.Errorf("invalid repository ID %q", sdk.ShownOperand(value))
		}
	}
	return nil
}

func (p *DnfPlugin) handleAddRepository(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	return p.handleRepository(ctx, cc, "add-repository", items, settings)
}

func (p *DnfPlugin) handleEnableRepository(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	return p.handleRepository(ctx, cc, "enable-repository", items, settings)
}

func (p *DnfPlugin) handleEnableCopr(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	return p.handleRepository(ctx, cc, "enable-copr", items, settings)
}

func (p *DnfPlugin) handleImportKey(ctx context.Context, cc *sdk.CommandContext, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	return p.handleRepository(ctx, cc, "import-key", items, settings)
}

func dnfMajorVersion(ctx context.Context) (string, error) {
	output, _, err := sdk.RunQuery(ctx, "dnf", "--version")
	if err != nil {
		return "", fmt.Errorf("detect DNF version: %w", err)
	}
	match := dnfVersion.FindStringSubmatch(strings.TrimSpace(output))
	if match == nil {
		return "", fmt.Errorf("unsupported DNF version output %q", strings.TrimSpace(output))
	}
	return match[1], nil
}

func (p *DnfPlugin) handleRepository(ctx context.Context, cc *sdk.CommandContext, command string, items []DnfItem, settings DnfSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = applyUnattended(ctx, settings)
	value, err := extractSingleRepoArg(command, items, settings)
	if err != nil {
		return nil, err
	}
	if err := validateRepoArg(command, value); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: sdk.ShownOperand(value), Status: sdk.StatusPlanned}}, nil
	}
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}

	switch command {
	case "enable-copr":
		if err := sdk.ExecCommandWithContext(ctx, true, "dnf", "copr", "enable", "-y", value); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: sdk.ShownOperand(value), Status: sdk.StatusInstalled}}, nil
	case "import-key":
		if err := sdk.ExecCommandWithContext(ctx, true, "rpm", "--import", value); err != nil {
			return nil, err
		}
		return []sdk.Result{{Item: sdk.ShownOperand(value), Status: sdk.StatusInstalled}}, nil
	}

	// Probe the actual dnf executable, which may be a DNF5 symlink. Do not
	// retry mutations with another syntax after failure.
	major, err := dnfMajorVersion(ctx)
	if err != nil {
		return nil, err
	}
	var native []string
	switch {
	case command == "add-repository" && major == "5":
		native = []string{"config-manager", "addrepo", "--from-repofile=" + value}
	case command == "add-repository":
		native = []string{"config-manager", "--add-repo", value}
	case major == "5":
		native = []string{"config-manager", "setopt", value + ".enabled=1"}
	default:
		native = []string{"config-manager", "--set-enabled", value}
	}
	if err := sdk.ExecCommandWithContext(ctx, true, "dnf", native...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: sdk.ShownOperand(value), Status: sdk.StatusInstalled}}, nil
}
